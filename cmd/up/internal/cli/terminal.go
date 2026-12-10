package cli

import (
	"io"
	"os"

	"golang.org/x/term"
)

// UseColor reports whether writer is a terminal that accepts colors. Colors
// are turned off by NO_COLOR, see https://no-color.org.
func UseColor(writer io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}

	return IsTerminal(writer)
}

// IsTerminal reports whether stream is a terminal.
func IsTerminal(stream any) bool {
	file, ok := stream.(*os.File)

	return ok && term.IsTerminal(int(file.Fd()))
}

// TerminalWidth returns the width of the terminal stream in columns, or 0 if
// it is not a terminal or reports no size.
func TerminalWidth(stream any) int {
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
