package selfupdate

import (
	"io"
	"time"
)

// NewProgressBarWithClock creates a progress bar that is timed by now.
func NewProgressBarWithClock(out io.Writer, total int64, now func() time.Time, opts ...Option) *ProgressBar {
	return newProgressBar(out, total, now, opts...)
}
