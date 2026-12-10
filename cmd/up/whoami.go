package main

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

// newWhoamiCommand returns the command that shows who a server authenticates
// the client as.
func newWhoamiCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "whoami [NAME]",
		Short: "Show who a server authenticates you as",
		Long: "Show the identity that the server called NAME, or the one in use, " +
			"authenticates the client as. The server reports it, so it reflects the " +
			"name, email address and groups that the server sees.",
		Args: cobra.MaximumNArgs(1),
	}

	path := addConfigFlag(cmd.Flags())

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return newSession(cmd, *path).showIdentity(cmd.Context(), firstArg(args))
	}

	return cmd
}

// showIdentity prints the identity that the server called name, or the one in
// use, authenticates the client as.
func (s *session) showIdentity(ctx context.Context, name string) error {
	cfg, err := loadClientConfig(s.configPath)
	if err != nil {
		return err
	}

	entry, err := cfg.server(name)
	if err != nil {
		return err
	}

	token, err := s.bearerToken(ctx, entry)
	if err != nil {
		return err
	}

	user, err := s.whoami(ctx, entry, token)
	if err != nil {
		return err
	}

	groups := strings.Join(user.Status.Groups, ", ")
	if groups == "" {
		groups = "none"
	}

	table := tabwriter.NewWriter(s.out, 0, 0, 1, ' ', 0)
	_, _ = fmt.Fprintf(table, "Server:\t%s (%s)\n", entry.Name, entry.URL)
	_, _ = fmt.Fprintf(table, "User:\t%s\n", displayName(user))
	_, _ = fmt.Fprintf(table, "Subject:\t%s\n", user.Metadata.Name)
	_, _ = fmt.Fprintf(table, "Groups:\t%s\n", groups)
	_, _ = fmt.Fprintf(table, "Expires:\t%s\n", expiresIn(user.Status.Expiry, time.Now()))

	return table.Flush() //nolint:wrapcheck // Writing to the output only fails with it.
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
