// Package secret provides `up secret`, which manages the secrets of services
// in their environments.
package secret

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	domain "github.com/nicklasfrahm-dev/platform/pkg/domain/secret"
)

var (
	errNoValue    = errors.New("no value given")
	errValueLarge = fmt.Errorf("value is larger than %d bytes", domain.MaxValueSize)
)

// options are the flags shared by the secret commands.
type options struct {
	configPath  *string
	environment string
	service     string
}

// RootCommand returns the commands that manage the secrets of services.
func RootCommand() *cobra.Command {
	opts := &options{}

	cmd := &cobra.Command{
		Use:     "secret",
		Aliases: []string{"secrets"},
		Short:   "Manage the secrets of services",
		Long: "Manage the secrets of a service in an environment. The server stores them " +
			"in its secret provider, from which they are synced into the Secret " +
			"<service>-secrets of the instances of the service in that environment " +
			"and exposed to them as environment variables. Instances pick up " +
			"changes when their pods restart.\n\n" +
			"Keys are environment variable names in upper case, such as DATABASE_URL.",
		Args: cobra.NoArgs,
	}

	flags := cmd.PersistentFlags()
	opts.configPath = client.AddConfigFlag(flags)
	flags.StringVarP(&opts.environment, "env", "e", "", "environment of the service, such as prd (required)")
	flags.StringVarP(&opts.service, "svc", "s", "", "name of the service, such as up (required)")

	_ = cmd.MarkPersistentFlagRequired("env")
	_ = cmd.MarkPersistentFlagRequired("svc")

	cmd.AddCommand(newSecretSetCommand(opts), newSecretGetCommand(opts), newSecretListCommand(opts),
		newSecretUnsetCommand(opts))

	return cmd
}

// newSecretSetCommand returns the command that creates or updates a secret.
func newSecretSetCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "set KEY",
		Short: "Create or update a secret",
		Long: "Create or update the secret KEY. The value is prompted for without echoing " +
			"it on a terminal, and read from stdin otherwise, which also allows values " +
			"spanning several lines, such as private keys. A single trailing newline " +
			"of stdin is dropped. The value is never taken from the command line, so " +
			"that it does not end up in the history of the shell.",
		Example: "  up secret set DATABASE_URL --env prd --svc up\n" +
			"  up secret set PRIVATE_KEY --env prd --svc up < key.pem",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, err := validateKey(args[0])
			if err != nil {
				return err
			}

			sess := newSession(cmd, opts)

			value, err := readValue(sess.Stdin, sess.ErrOut, key)
			if err != nil {
				return err
			}

			return sess.set(cmd.Context(), key, value)
		},
	}
}

// newSecretGetCommand returns the command that prints the value of a secret.
func newSecretGetCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "get KEY",
		Short: "Print the value of a secret",
		Long: "Print the value of the secret KEY. A newline is only appended on a " +
			"terminal, so that the value can be redirected to a file as is.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, err := validateKey(args[0])
			if err != nil {
				return err
			}

			return newSession(cmd, opts).get(cmd.Context(), key)
		},
	}
}

// newSecretListCommand returns the command that lists the secrets.
func newSecretListCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List the secrets without their values",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return newSession(cmd, opts).list(cmd.Context())
		},
	}
}

// newSecretUnsetCommand returns the command that deletes a secret.
func newSecretUnsetCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:     "unset KEY",
		Aliases: []string{"delete", "rm"},
		Short:   "Delete a secret",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, err := validateKey(args[0])
			if err != nil {
				return err
			}

			return newSession(cmd, opts).unset(cmd.Context(), key)
		},
	}
}

// validateKey checks the key before anything is sent to the server.
func validateKey(key string) (string, error) {
	err := domain.ValidateKey(key)
	if err != nil {
		return "", cli.NewError(err).WithHint("Use an environment variable name in upper case, such as " +
			strings.ToUpper(strings.NewReplacer("-", "_", ".", "_", " ", "_").Replace(key)) + ".")
	}

	return key, nil
}

// readValue prompts for the value without echoing it if stdin is a terminal,
// and reads all of stdin otherwise.
func readValue(stdin io.Reader, prompt io.Writer, key string) (string, error) {
	if file, ok := stdin.(*os.File); ok && cli.IsTerminal(file) {
		_, _ = fmt.Fprintf(prompt, "Value of %s (hidden): ", key)

		value, err := term.ReadPassword(int(file.Fd()))

		_, _ = fmt.Fprintln(prompt)

		if err != nil {
			return "", fmt.Errorf("failed to read value: %w", err)
		}

		if len(value) == 0 {
			return "", cli.NewError(errNoValue).WithHint("Type the value of " + key + " and press Enter.")
		}

		return string(value), nil
	}

	data, err := io.ReadAll(io.LimitReader(stdin, domain.MaxValueSize+2)) //nolint:mnd // Room for a newline.
	if err != nil {
		return "", fmt.Errorf("failed to read value from stdin: %w", err)
	}

	value := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")

	switch {
	case value == "":
		return "", cli.NewError(errNoValue).WithHint("Pipe the value to stdin, such as `up secret set " + key +
			" --env prd --svc up < value.txt`, or run the command in a terminal to be prompted.")
	case len(value) > domain.MaxValueSize:
		return "", cli.NewError(errValueLarge)
	default:
		return value, nil
	}
}

// session is the session of the command, which adds its own steps and the
// service and environment of the secrets to the one of the client.
type session struct {
	*client.Session

	environment string
	service     string

	entry client.Server
	token string
}

// newSession returns the session of cmd with the flags of opts.
func newSession(cmd *cobra.Command, opts *options) *session {
	return &session{
		Session:     client.NewSession(cmd, *opts.configPath),
		environment: opts.environment,
		service:     opts.service,
	}
}

func (s *session) set(ctx context.Context, key, value string) error {
	var stored domain.Secret

	err := s.send(ctx, http.MethodPut, key, domain.SecretValue{Value: value}, &stored)
	if err != nil {
		return err
	}

	style := cli.NewStyler(s.Out)

	version := ""
	if stored.Status.Version > 0 {
		version = style.Muted(" (version " + strconv.Itoa(stored.Status.Version) + ")")
	}

	_, err = fmt.Fprintf(s.Out, "%s%s\n%s\n", style.Success("Set "+style.Name(key)+" of "+s.scope()+"."), version,
		style.Muted("Instances pick it up when their pods restart."))

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

func (s *session) get(ctx context.Context, key string) error {
	var got domain.Secret

	err := s.send(ctx, http.MethodGet, key, nil, &got)
	if err != nil {
		return err
	}

	value := got.Spec.Value
	if cli.IsTerminal(s.Out) {
		value += "\n"
	}

	_, err = io.WriteString(s.Out, value)

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

func (s *session) list(ctx context.Context) error {
	var list domain.SecretList

	err := s.send(ctx, http.MethodGet, "", nil, &list)
	if err != nil {
		return err
	}

	style := cli.NewStyler(s.Out)

	if len(list.Items) == 0 {
		_, err = fmt.Fprintf(s.Out, "No secrets for %s. Add one with %s.\n", s.scope(),
			style.Command("up secret set KEY --env "+s.environment+" --svc "+s.service))

		return err //nolint:wrapcheck // Writing to the output only fails with it.
	}

	// Escape sequences would break the alignment of the columns, so only the
	// aligned header is styled.
	var buf bytes.Buffer

	table := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0) //nolint:mnd // Column padding.
	_, _ = fmt.Fprintln(table, "KEY\tVERSION\tUPDATED")

	for _, item := range list.Items {
		version, updated := "", ""
		if item.Status.Version > 0 {
			version = strconv.Itoa(item.Status.Version)
		}

		if !item.Status.UpdatedAt.IsZero() {
			updated = item.Status.UpdatedAt.UTC().Format(time.RFC3339)
		}

		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\n", item.Metadata.Name, version, updated)
	}

	_ = table.Flush()

	header, rows, _ := strings.Cut(buf.String(), "\n")

	_, err = fmt.Fprintf(s.Out, "%s\n%s", style.Muted(header), rows)

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

func (s *session) unset(ctx context.Context, key string) error {
	err := s.send(ctx, http.MethodDelete, key, nil, nil)
	if err != nil {
		return err
	}

	style := cli.NewStyler(s.Out)
	_, err = fmt.Fprintln(s.Out, style.Success("Unset "+style.Name(key)+" of "+s.scope()+"."))

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

// scope names the service and environment of the secrets.
func (s *session) scope() string {
	return s.service + " in " + s.environment
}

// signIn picks the server in use and gets a token for it.
func (s *session) signIn(ctx context.Context) error {
	cfg, err := client.LoadConfig(s.ConfigPath)
	if err != nil {
		return err
	}

	s.entry, err = cfg.Server("")
	if err != nil {
		return err
	}

	s.token, err = s.BearerToken(ctx, s.entry)

	return err
}

// send sends a request with method to the secret API for the service and
// environment of the session, and the secret key unless it is empty. A
// successful response is decoded into out unless it is nil. Problems that
// the user can solve come with a hint.
func (s *session) send(ctx context.Context, method, key string, body, out any) error {
	err := s.signIn(ctx)
	if err != nil {
		return err
	}

	path := "/api/v1/services/" + url.PathEscape(s.service) +
		"/environments/" + url.PathEscape(s.environment) + "/secrets"
	if key != "" {
		path += "/" + url.PathEscape(key)
	}

	data, err := s.Send(ctx, s.entry, s.token, method, path, body, "application/json")
	if err != nil {
		return withHint(err)
	}

	if out == nil {
		return nil
	}

	err = json.Unmarshal(data, out)
	if err != nil {
		return fmt.Errorf("failed to decode response: %w", err)
	}

	return nil
}

// withHint adds a hint to the problems that the user can solve, which the
// server explains in the detail of the error.
func withHint(err error) error {
	switch {
	case errors.Is(err, client.ErrNotFound) && strings.Contains(err.Error(), domain.ErrNotDeployed.Error()):
		return cli.NewError(err).WithHint("Secrets are stored per environment that the service is " +
			"deployed to, as defined by the release files in deploy/clusters.")
	case strings.Contains(err.Error(), domain.ErrNotConfigured.Error()):
		return cli.NewError(err).WithHint("The server has no secret provider, " +
			"set UP_SECRET_MANAGER_PROVIDER on the server.")
	default:
		return err
	}
}
