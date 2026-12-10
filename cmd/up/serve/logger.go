package serve

import (
	"io"
	"log/slog"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
)

// newLogger returns the logger of the server, which writes to writer. On a
// terminal, such as during development, logs are human readable, otherwise
// they are JSON for log collectors.
func newLogger(writer io.Writer, level slog.Leveler) *slog.Logger {
	if cli.IsTerminal(writer) {
		return slog.New(cli.NewTintHandler(writer, level))
	}

	return slog.New(slog.NewJSONHandler(writer, &slog.HandlerOptions{Level: level}))
}
