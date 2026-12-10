package main

import (
	"io"
	"log/slog"
	"time"

	"github.com/lmittmann/tint"
)

// newLogger returns the logger of the server, which writes to writer. On a
// terminal, such as during development, logs are human readable, otherwise
// they are JSON for log collectors.
func newLogger(writer io.Writer, level slog.Leveler) *slog.Logger {
	if isTerminal(writer) {
		return slog.New(newTintHandler(writer, level))
	}

	return slog.New(slog.NewJSONHandler(writer, &slog.HandlerOptions{Level: level}))
}

// newTintHandler returns a human readable handler that writes to writer. It
// is colored if writer is a terminal that accepts colors.
func newTintHandler(writer io.Writer, level slog.Leveler) slog.Handler {
	return tint.NewTextHandler(writer, &tint.Options{
		Level:      level,
		TimeFormat: time.TimeOnly,
		NoColor:    !useColor(writer),
	})
}
