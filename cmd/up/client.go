package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/pkg/discovery"
	"github.com/nicklasfrahm-dev/platform/pkg/version"
)

// serverURLHint suggests how to give the URL of a server without a prompt.
const serverURLHint = "Pass --server to run without a terminal."

// discoveryTimeout bounds pulling the configuration from a server.
const discoveryTimeout = 10 * time.Second

var (
	errNoServerURL = errors.New("no server URL given")
	errDeclined    = errors.New("configuration was declined, nothing was changed")
)

// newVersionCommand returns the command that prints the version of up.
func newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version of up",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), version.String())

			return err //nolint:wrapcheck // Writing to the output only fails with it.
		},
	}
}

// newConfigCommand returns the commands that manage the servers of the client.
func newConfigCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Manage the servers of the client",
		Args:  cobra.NoArgs,
	}

	path := addConfigFlag(cmd.PersistentFlags())

	cmd.AddCommand(newConfigAddCommand(path), newConfigUseCommand(path), newConfigListCommand(path))

	return cmd
}

// addOptions are the flags of `up config add`.
type addOptions struct {
	server     string
	name       string
	autoAccept bool
}

// newConfigAddCommand returns the command that pulls the configuration of a
// server and adds it to the client.
func newConfigAddCommand(path *string) *cobra.Command {
	var opts addOptions

	cmd := &cobra.Command{
		Use:   "add",
		Short: "Add a server and pull its configuration",
		Long: "Add a server and pull its configuration from its discovery document. " +
			"Without --server, the URL of the server is prompted for. The pulled " +
			"configuration must be reviewed and accepted, as it may tell the client " +
			"to run a command, unless --auto-accept is set.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runConfigAdd(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), *path, opts)
		},
	}

	cmd.Flags().StringVar(&opts.server, "server", "", "base URL of the server, such as https://up.example.com")
	cmd.Flags().StringVar(&opts.name, "name", "", "name of the server (default: the host and port of its origin)")
	cmd.Flags().BoolVar(&opts.autoAccept, "auto-accept", false,
		"accept the pulled configuration without reviewing it")

	return cmd
}

// runConfigAdd pulls the configuration of a server, lets the user review it
// and saves it to the client configuration at path.
func runConfigAdd(ctx context.Context, stdin io.Reader, out io.Writer, path string, opts addOptions) error {
	ask := newPrompter(stdin, out)

	serverURL, err := resolveServerURL(ctx, ask, opts.server)
	if err != nil {
		return err
	}

	remote, err := fetch(ctx, serverURL)
	if err != nil {
		return fmt.Errorf("failed to pull configuration: %w", err)
	}

	// The host and port of the origin tell servers apart by default, also
	// servers on the same host.
	added := server{Name: cmp.Or(opts.name, serverURL.Host), URL: serverURL.String(), Config: remote.Spec}

	err = validateServerName(added.Name)
	if err != nil {
		return err
	}

	cfg, err := loadClientConfig(path)
	if err != nil {
		return err
	}

	if !opts.autoAccept {
		err = review(ctx, ask, out, cfg, added, remote.Status.Version)
		if err != nil {
			return err
		}
	}

	return saveAdded(out, path, cfg, added)
}

// fetch pulls the client configuration of the server.
func fetch(ctx context.Context, serverURL *url.URL) (discovery.ClientConfiguration, error) {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()

	return discovery.Fetch(ctx, http.DefaultClient, serverURL) //nolint:wrapcheck // The caller wraps it.
}

// resolveServerURL parses the URL of the server, which is prompted for if
// raw is empty.
func resolveServerURL(ctx context.Context, ask prompter, raw string) (*url.URL, error) {
	if raw == "" {
		var err error

		raw, err = ask.serverURL(ctx)
		if err != nil {
			return nil, newCLIError(fmt.Errorf("%w: %w", errNoServerURL, err)).WithHint(serverURLHint)
		}

		if raw == "" {
			return nil, newCLIError(errNoServerURL).WithHint(serverURLHint)
		}
	}

	serverURL, err := discovery.ParseServerURL(raw)
	if err != nil {
		return nil, fmt.Errorf("failed to add server: %w", err)
	}

	return serverURL, nil
}

// saveAdded adds the server to the client configuration at path. The first
// server is used right away.
func saveAdded(out io.Writer, path string, cfg *clientConfig, added server) error {
	replaced := cfg.upsert(added)
	if cfg.Current == "" {
		cfg.Current = added.Name
	}

	err := cfg.save(path)
	if err != nil {
		return err
	}

	return reportAdded(out, cfg, added, replaced)
}

// review shows the pulled configuration and asks the user to accept it.
func review(
	ctx context.Context,
	ask prompter,
	out io.Writer,
	cfg *clientConfig,
	added server,
	serverVersion string,
) error {
	// YAML escapes control characters, so the server cannot hide anything
	// from the user with escape sequences.
	data, err := marshalYAML(added)
	if err != nil {
		return fmt.Errorf("failed to encode configuration: %w", err)
	}

	style := newStyler(out)

	_, _ = fmt.Fprintf(out, "%s %s %s:\n\n%s\n", style.bold("Configuration pulled from"), style.link(added.URL),
		style.muted(fmt.Sprintf("(version %q)", serverVersion)), style.yaml(data))

	if exec := added.Config.Authentication.Exec; exec != nil {
		_, _ = fmt.Fprint(out, style.warning("The server asks up to run this command to authenticate:",
			style.bold(fmt.Sprintf("  %q %q", exec.Cmd, exec.Args))))
	}

	verb := "Add"
	if cfg.lookup(added.Name) >= 0 {
		verb = "Replace"
	}

	accepted, err := ask.confirm(ctx, fmt.Sprintf("%s server %q?", verb, added.Name), verb)
	if err != nil || !accepted {
		return errDeclined
	}

	return nil
}

// reportAdded tells the user which server was added and which one is used.
func reportAdded(out io.Writer, cfg *clientConfig, added server, replaced bool) error {
	verb := "Added"
	if replaced {
		verb = "Replaced"
	}

	style := newStyler(out)

	_, err := fmt.Fprintln(out, style.success(verb+" server "+style.name(added.Name)+"."))
	if err != nil {
		return err //nolint:wrapcheck // Writing to the output only fails with it.
	}

	if cfg.Current == added.Name {
		_, err = fmt.Fprintf(out, "Using server %s.\n", style.name(added.Name))
	} else {
		_, err = fmt.Fprintf(out, "Switch to it with %s.\n", style.command("up config use "+added.Name))
	}

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

// newConfigUseCommand returns the command that switches the server used by
// the client.
func newConfigUseCommand(path *string) *cobra.Command {
	return &cobra.Command{
		Use:   "use NAME",
		Short: "Switch to another server",
		Args:  cobra.ExactArgs(1),
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}

			cfg, err := loadClientConfig(*path)
			if err != nil {
				return nil, cobra.ShellCompDirectiveError
			}

			names := make([]string, 0, len(cfg.Servers))
			for _, entry := range cfg.Servers {
				names = append(names, entry.Name)
			}

			return names, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadClientConfig(*path)
			if err != nil {
				return err
			}

			err = cfg.use(args[0])
			if err != nil {
				return err
			}

			err = cfg.save(*path)
			if err != nil {
				return err
			}

			style := newStyler(cmd.OutOrStdout())
			_, err = fmt.Fprintln(cmd.OutOrStdout(), style.success("Using server "+style.name(args[0])+"."))

			return err //nolint:wrapcheck // Writing to the output only fails with it.
		},
	}
}

// listServers writes a table of the servers of cfg to out. The header is
// dimmed and the server in use is highlighted on terminals.
func listServers(out io.Writer, cfg *clientConfig) error {
	// Escape sequences would break the alignment of the columns, so the lines
	// are styled once they are aligned.
	var buf bytes.Buffer

	table := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0) //nolint:mnd // Column padding.
	_, _ = fmt.Fprintln(table, "CURRENT\tNAME\tURL\tAUTH")

	for _, entry := range cfg.Servers {
		current := ""
		if entry.Name == cfg.Current {
			current = "*"
		}

		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\n",
			current, entry.Name, entry.URL, entry.Config.Authentication.Type)
	}

	_ = table.Flush()

	style := newStyler(out)
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")

	for index, line := range lines {
		switch {
		case index == 0:
			line = style.muted(line)
		case cfg.Servers[index-1].Name == cfg.Current:
			line = style.bold(line)
		}

		_, err := fmt.Fprintln(out, line)
		if err != nil {
			return err //nolint:wrapcheck // Writing to the output only fails with it.
		}
	}

	return nil
}

// newConfigListCommand returns the command that lists the servers of the
// client and marks the one that is used.
func newConfigListCommand(path *string) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List the servers",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadClientConfig(*path)
			if err != nil {
				return err
			}

			return listServers(cmd.OutOrStdout(), cfg)
		},
	}
}
