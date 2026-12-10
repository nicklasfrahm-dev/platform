package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/pkg/version"
)

// logo is "UP" in the ANSI Shadow figlet font.
const logo = `
██╗   ██╗██████╗
██║   ██║██╔══██╗
██║   ██║██████╔╝
██║   ██║██╔═══╝
╚██████╔╝██║
 ╚═════╝ ╚═╝`

// logoWidth is the width of the logo in columns, which aligns the version.
const logoWidth = 17

// logoColors fade the lines of the logo from light pink to the brand color of
// up, #e91e63, in the 256-color palette of the terminal.
//
//nolint:gochecknoglobals // A constant table.
var logoColors = []int{218, 212, 205, 204, 197, 161}

// banner renders the logo with the version next to its last line. It is
// colored if color is true.
func banner(color bool) string {
	lines := strings.Split(strings.TrimPrefix(logo, "\n"), "\n")

	var out strings.Builder

	for index, line := range lines {
		last := index == len(lines)-1
		if last {
			line += strings.Repeat(" ", max(logoWidth-len([]rune(line)), 0))
		}

		if color {
			line = fmt.Sprintf("\x1b[38;5;%dm%s\x1b[0m", logoColors[index%len(logoColors)], line)
		}

		out.WriteString(line)

		if last {
			out.WriteString(" ")
			out.WriteString(version.String())
		}

		out.WriteString("\n")
	}

	return out.String()
}

// withBanner shows the banner above the help of root, but not above the help
// of its subcommands.
func withBanner(root *cobra.Command) {
	help := root.HelpFunc()

	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		if cmd == root {
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintln(out, banner(cli.UseColor(out)))
		}

		help(cmd, args)
	})
}
