// Package whoami provides `up whoami`, which shows who a server authenticates
// the client as.
package whoami

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
)

// RootCommand returns the command that shows who a server authenticates
// the client as.
func RootCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "whoami [NAME]",
		Short: "Show who a server authenticates you as",
		Long: "Show the identity that the server called NAME, or the one in use, " +
			"authenticates the client as. The server reports it, so it reflects the " +
			"name, email address and groups that the server sees.",
		Args: cobra.MaximumNArgs(1),
	}

	path := client.AddConfigFlag(cmd.Flags())

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return newSession(cmd, *path).showIdentity(cmd.Context(), cli.FirstArg(args))
	}

	return cmd
}

// showIdentity prints the identity that the server called name, or the one in
// use, authenticates the client as.
func (s *session) showIdentity(ctx context.Context, name string) error {
	cfg, err := client.LoadConfig(s.ConfigPath)
	if err != nil {
		return err
	}

	entry, err := cfg.Server(name)
	if err != nil {
		return err
	}

	token, err := s.BearerToken(ctx, entry)
	if err != nil {
		return err
	}

	user, err := s.Whoami(ctx, entry, token)
	if err != nil {
		return err
	}

	groups := strings.Join(user.Status.Groups, ", ")
	if groups == "" {
		groups = "none"
	}

	style := cli.NewStyler(s.Out)
	fields := []struct{ label, value string }{
		{"Server:", style.Bold(entry.Name) + " (" + style.Link(entry.URL) + ")"},
		{"User:", style.Bold(client.DisplayName(user))},
		{"Subject:", user.Metadata.Name},
		{"Groups:", groups},
		{"Expires:", expiresIn(user.Status.Expiry, time.Now())},
	}

	// The labels are padded before they are styled, as escape sequences would
	// break the alignment.
	for _, field := range fields {
		_, err = fmt.Fprintf(s.Out, "%s %s\n", style.Muted(fmt.Sprintf("%-8s", field.label)), field.value)
		if err != nil {
			return err //nolint:wrapcheck // Writing to the output only fails with it.
		}
	}

	return nil
}

// expiresIn formats when expiry is, relative to now.
func expiresIn(expiry, now time.Time) string {
	formatted := expiry.UTC().Format(time.RFC3339)

	remaining := expiry.Sub(now).Round(time.Minute)
	if remaining <= 0 {
		return formatted + " (expired)"
	}

	// Durations rounded to minutes end in 0s, and whole hours in h0m.
	duration := strings.TrimSuffix(remaining.String(), "0s")
	if strings.HasSuffix(duration, "h0m") {
		duration = strings.TrimSuffix(duration, "0m")
	}

	return fmt.Sprintf("%s (in %s)", formatted, duration)
}

// session is the session of the command, which adds its own steps to the
// one of the client.
type session struct {
	*client.Session
}

// newSession returns the session of cmd with the client configuration at
// path.
func newSession(cmd *cobra.Command, path string) *session {
	return &session{Session: client.NewSession(cmd, path)}
}
