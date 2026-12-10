// Package logout provides `up logout`, which deletes the stored credentials of
// a server.
package logout

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
)

// RootCommand returns the command that deletes the credentials of a
// server.
func RootCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "logout [NAME]",
		Short: "Sign out of a server",
		Long:  "Delete the stored credentials of the server called NAME, or of the one in use.",
		Args:  cobra.MaximumNArgs(1),
	}

	path := client.AddConfigFlag(cmd.Flags())

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return newSession(cmd, *path).logout(cli.FirstArg(args))
	}

	return cmd
}

// logout deletes the credentials of the server called name, or of the one in
// use.
func (s *session) logout(name string) error {
	cfg, err := client.LoadConfig(s.ConfigPath)
	if err != nil {
		return err
	}

	entry, err := cfg.Server(name)
	if err != nil {
		return err
	}

	err = os.Remove(client.CredentialsPath(s.ConfigPath, entry.Name))
	if errors.Is(err, os.ErrNotExist) {
		_, err = fmt.Fprintf(s.Out, "Not signed in to %s.\n", cli.NewStyler(s.Out).Name(entry.Name))

		return err //nolint:wrapcheck // Writing to the output only fails with it.
	}

	if err != nil {
		return fmt.Errorf("failed to delete credentials: %w", err)
	}

	style := cli.NewStyler(s.Out)
	_, err = fmt.Fprintln(s.Out, style.Success("Signed out of "+style.Name(entry.Name)+"."))

	return err //nolint:wrapcheck // Writing to the output only fails with it.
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
