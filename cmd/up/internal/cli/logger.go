package cli

import (
	"io"
	"log/slog"
	"time"

	"github.com/lmittmann/tint"
)

// NewTintHandler returns a human readable handler that writes to writer. It
// is colored if writer is a terminal that accepts colors.
func NewTintHandler(writer io.Writer, level slog.Leveler) slog.Handler {
	return tint.NewTextHandler(writer, &tint.Options{
		Level:      level,
		TimeFormat: time.TimeOnly,
		NoColor:    !UseColor(writer),
	})
}
