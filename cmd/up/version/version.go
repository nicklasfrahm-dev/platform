// Package version provides `up version`, which prints the version of up.
package version

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/pkg/version"
)

// RootCommand returns the command that prints the version of up.
func RootCommand() *cobra.Command {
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
