// Package main provides up, the monolithic control plane of the platform. Its
// subcommands live in packages of their own, which provide them with
// RootCommand.
package main

import (
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/cmd/up/cluster"
	"github.com/nicklasfrahm-dev/platform/cmd/up/config"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/cmd/up/login"
	"github.com/nicklasfrahm-dev/platform/cmd/up/logout"
	"github.com/nicklasfrahm-dev/platform/cmd/up/secret"
	"github.com/nicklasfrahm-dev/platform/cmd/up/serve"
	"github.com/nicklasfrahm-dev/platform/cmd/up/talos"
	"github.com/nicklasfrahm-dev/platform/cmd/up/upgrade"
	versioncmd "github.com/nicklasfrahm-dev/platform/cmd/up/version"
	"github.com/nicklasfrahm-dev/platform/cmd/up/whoami"
	"github.com/nicklasfrahm-dev/platform/pkg/selfupdate"
	"github.com/nicklasfrahm-dev/platform/pkg/version"
)

func main() {
	// The client logs for humans, `up serve` replaces the logger with its own.
	slog.SetDefault(slog.New(cli.NewTintHandler(os.Stderr, slog.LevelInfo)))

	err := newRootCommand(upgrade.NewUpdater()).Execute()
	if err != nil {
		cli.PrintError(os.Stderr, err)
		os.Exit(1)
	}
}

// newRootCommand returns the command line of up. Without a subcommand, up
// runs as a client of the control plane, while `up serve` runs the server.
// After every command, up recommends an upgrade if updater finds a newer
// release.
func newRootCommand(updater *selfupdate.Client) *cobra.Command {
	root := &cobra.Command{
		Use:   "up",
		Short: "Client of up, the control plane of the platform",
		Args:  cobra.NoArgs,
		// Errors are printed by main for humans, together with their hints.
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
		PersistentPostRun: func(cmd *cobra.Command, _ []string) {
			upgrade.CheckVersion(cmd, updater, version.String())
		},
	}

	root.AddCommand(serve.RootCommand(), config.RootCommand(), login.RootCommand(), logout.RootCommand(),
		whoami.RootCommand(), secret.RootCommand(), cluster.RootCommand(), talos.RootCommand(),
		versioncmd.RootCommand(), upgrade.RootCommand())
	withBanner(root)

	return root
}
