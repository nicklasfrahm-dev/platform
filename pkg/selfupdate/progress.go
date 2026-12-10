package selfupdate

import (
	"fmt"
	"io"
	"strings"
)

// barWidth is the number of cells of a progress bar.
const barWidth = 30

// mebibyte is the unit of the transferred bytes shown by a progress bar.
const mebibyte = 1 << 20

// percent is the scale of a percentage.
const percent = 100

// ProgressBar is a writer that draws the progress of a transfer of a known
// size on a single line, such as:
//
//	[===============>              ]  52%  3.6/6.9 MiB
type ProgressBar struct {
	out     io.Writer
	total   int64
	written int64
	// drawn is the last drawn percentage, so that the bar is only redrawn
	// when it changes.
	drawn int
}

// NewProgressBar creates a progress bar for a transfer of total bytes that
// draws to out.
func NewProgressBar(out io.Writer, total int64) *ProgressBar {
	return &ProgressBar{out: out, total: total, drawn: -1}
}

// Write counts the transferred bytes and redraws the bar. It never fails, so
// that drawing does not abort the transfer.
func (p *ProgressBar) Write(data []byte) (int, error) {
	p.written += int64(len(data))

	if current := p.percentage(); current != p.drawn {
		p.drawn = current
		p.draw()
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

func (p *ProgressBar) draw() {
	filled := p.drawn * barWidth / percent

	bar := strings.Repeat("=", filled)
	if filled < barWidth {
		bar += ">" + strings.Repeat(" ", barWidth-filled-1)
	}

	_, _ = fmt.Fprintf(p.out, "\r[%s] %3d%%  %.1f/%.1f MiB",
		bar, p.drawn, float64(p.written)/mebibyte, float64(p.total)/mebibyte)
}
