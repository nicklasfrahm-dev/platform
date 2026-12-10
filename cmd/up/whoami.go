package main

import (
	"context"
	"fmt"
	"strings"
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

	style := newStyler(s.out)
	fields := []struct{ label, value string }{
		{"Server:", style.bold(entry.Name) + " (" + style.link(entry.URL) + ")"},
		{"User:", style.bold(displayName(user))},
		{"Subject:", user.Metadata.Name},
		{"Groups:", groups},
		{"Expires:", expiresIn(user.Status.Expiry, time.Now())},
	}

	// The labels are padded before they are styled, as escape sequences would
	// break the alignment.
	for _, field := range fields {
		_, err = fmt.Fprintf(s.out, "%s %s\n", style.muted(fmt.Sprintf("%-8s", field.label)), field.value)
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
