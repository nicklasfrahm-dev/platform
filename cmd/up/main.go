// Package main provides up, the monolithic control plane of the platform. Its
// subcommands live in packages of their own, which provide them with
// RootCommand.
package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/cmd/up/cluster"
	"github.com/nicklasfrahm-dev/platform/cmd/up/config"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/cmd/up/login"
	"github.com/nicklasfrahm-dev/platform/cmd/up/logout"
	"github.com/nicklasfrahm-dev/platform/cmd/up/network"
	"github.com/nicklasfrahm-dev/platform/cmd/up/secret"
	"github.com/nicklasfrahm-dev/platform/cmd/up/serve"
	"github.com/nicklasfrahm-dev/platform/cmd/up/talos"
	"github.com/nicklasfrahm-dev/platform/cmd/up/task"
	"github.com/nicklasfrahm-dev/platform/cmd/up/upgrade"
	versioncmd "github.com/nicklasfrahm-dev/platform/cmd/up/version"
	"github.com/nicklasfrahm-dev/platform/cmd/up/whoami"
	"github.com/nicklasfrahm-dev/platform/pkg/selfupdate"
	"github.com/nicklasfrahm-dev/platform/pkg/version"
)

func main() {
	// The client logs for humans, `up serve` replaces the logger with its own.
	slog.SetDefault(slog.New(cli.NewTintHandler(os.Stderr, slog.LevelInfo)))

	os.Exit(execute(newRootCommand(), upgrade.NewUpdater(), os.Args[1:]))
}

// execute runs the command of args with root. Meanwhile, it checks in the
// background whether updater finds a newer release, which it recommends after
// the command, even if the command failed or only printed its help. It
// returns the exit code of up.
func execute(root *cobra.Command, updater *selfupdate.Client, args []string) int {
	check := upgrade.StartVersionCheck(context.Background(), root, args, updater, version.String())

	root.SetArgs(args)

	err := root.Execute()
	if err != nil {
		cli.PrintError(root.ErrOrStderr(), err)
	}

	check.Report(root.ErrOrStderr())

	if err != nil {
		return 1
	}

	return 0
}

// newRootCommand returns the command line of up. Without a subcommand, up
// runs as a client of the control plane, while `up serve` runs the server.
func newRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:   "up",
		Short: "Client of up, the control plane of the platform",
		Args:  cobra.NoArgs,
		// Errors are printed by execute for humans, together with their hints.
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}

	root.AddCommand(serve.RootCommand(), config.RootCommand(), login.RootCommand(), logout.RootCommand(),
		whoami.RootCommand(), secret.RootCommand(), task.RootCommand(), cluster.RootCommand(), talos.RootCommand(),
		network.RootCommand(), versioncmd.RootCommand(), upgrade.RootCommand())
	withBanner(root)

	return root
}
