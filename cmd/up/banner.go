package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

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

// useColor reports whether writer is a terminal that accepts colors. Colors
// are turned off by NO_COLOR, see https://no-color.org.
func useColor(writer io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}

	return isTerminal(writer)
}

// isTerminal reports whether stream is a terminal.
func isTerminal(stream any) bool {
	file, ok := stream.(*os.File)

	return ok && term.IsTerminal(int(file.Fd()))
}

// terminalWidth returns the width of the terminal stream in columns, or 0 if
// it is not a terminal or reports no size.
func terminalWidth(stream any) int {
	file, ok := stream.(*os.File)
	if !ok {
		return 0
	}

	width, _, err := term.GetSize(int(file.Fd()))
	if err != nil {
		return 0
	}

	return width
}

// withBanner shows the banner above the help of root, but not above the help
// of its subcommands.
func withBanner(root *cobra.Command) {
	help := root.HelpFunc()

	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		if cmd == root {
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintln(out, banner(useColor(out)))
		}

		help(cmd, args)
	})
}
