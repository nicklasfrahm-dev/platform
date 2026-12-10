package selfupdate

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// barWidth is the number of cells of a progress bar.
const barWidth = 30

// mebibyte is the unit of the transferred bytes shown by a progress bar.
const mebibyte = 1 << 20

// percent is the scale of a percentage.
const percent = 100

// redrawInterval is how often a progress bar is redrawn at least, so that the
// speed and the remaining time stay current while the percentage does not
// change.
const redrawInterval = 250 * time.Millisecond

// clearLine erases the rest of a redrawn line, as it shrinks when the
// remaining time does.
const clearLine = "\x1b[K"

// ProgressBar is a writer that draws the progress of a transfer of a known
// size on a single line, with the average speed and the estimated remaining
// time, such as:
//
//	[===============>              ]  52%  3.6/6.9 MiB  1.8 MiB/s  ETA 2s
type ProgressBar struct {
	out     io.Writer
	total   int64
	written int64
	now     func() time.Time
	start   time.Time
	// drawn is the last drawn percentage and drawnAt the time it was drawn,
	// so that the bar is only redrawn when it changes or is outdated.
	drawn   int
	drawnAt time.Time
}

// NewProgressBar creates a progress bar for a transfer of total bytes that
// draws to out. The transfer is timed from now on.
func NewProgressBar(out io.Writer, total int64) *ProgressBar {
	return newProgressBar(out, total, time.Now)
}

func newProgressBar(out io.Writer, total int64, now func() time.Time) *ProgressBar {
	start := now()

	return &ProgressBar{out: out, total: total, now: now, start: start, drawn: -1, drawnAt: start}
}

// Write counts the transferred bytes and redraws the bar. It never fails, so
// that drawing does not abort the transfer.
func (p *ProgressBar) Write(data []byte) (int, error) {
	p.written += int64(len(data))

	now := p.now()
	if current := p.percentage(); current != p.drawn || now.Sub(p.drawnAt) >= redrawInterval {
		p.drawn = current
		p.drawnAt = now
		p.draw(now)
	}

	return len(data), nil
}

// Finish ends the line of the bar.
func (p *ProgressBar) Finish() {
	_, _ = fmt.Fprintln(p.out)
}

func (p *ProgressBar) percentage() int {
	if p.total <= 0 {
		return 0
	}

	return int(min(p.written, p.total) * percent / p.total)
}

func (p *ProgressBar) draw(now time.Time) {
	filled := p.drawn * barWidth / percent

	bar := strings.Repeat("=", filled)
	if filled < barWidth {
		bar += ">" + strings.Repeat(" ", barWidth-filled-1)
	}

	speed := p.speed(now)

	_, _ = fmt.Fprintf(p.out, "\r[%s] %3d%%  %.1f/%.1f MiB  %.1f MiB/s  ETA %s%s",
		bar, p.drawn, float64(p.written)/mebibyte, float64(p.total)/mebibyte,
		speed/mebibyte, p.remaining(speed), clearLine)
}

// speed returns the average speed of the transfer in bytes per second.
func (p *ProgressBar) speed(now time.Time) float64 {
	elapsed := now.Sub(p.start).Seconds()
	if elapsed <= 0 {
		return 0
	}

	return float64(p.written) / elapsed
}

// remaining returns the estimated remaining time of the transfer at speed,
// or -- if it cannot be estimated yet.
func (p *ProgressBar) remaining(speed float64) string {
	if speed <= 0 {
		return "--"
	}

	left := float64(max(p.total-p.written, 0)) / speed

	return (time.Duration(left * float64(time.Second))).Round(time.Second).String()
}
