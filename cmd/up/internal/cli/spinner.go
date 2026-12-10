package cli

import (
	"fmt"
	"io"
	"sync"
	"time"

	"charm.land/lipgloss/v2"
)

// spinnerInterval is how often the frame of a spinner advances.
const spinnerInterval = 80 * time.Millisecond

// spinnerFrames are the frames of a spinner, a dot circling in braille.
//
//nolint:gochecknoglobals // A constant table.
var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// Spinner animates a line of status while work is in progress, which stop
// replaces with the outcome. The line redraws itself, which only works on a
// terminal, so elsewhere only the outcome is written.
type Spinner struct {
	out    io.Writer
	style  Styler
	indent string

	mu    sync.Mutex
	text  string
	frame int

	done    chan struct{}
	stopped chan struct{}
}

// StartSpinner shows text with a spinner on out, indented by indent.
func StartSpinner(out io.Writer, indent, text string) *Spinner {
	spin := &Spinner{out: out, style: NewStyler(out), indent: indent, text: text}
	if !IsTerminal(out) {
		return spin
	}

	spin.done = make(chan struct{})
	spin.stopped = make(chan struct{})

	spin.draw()

	go spin.animate()

	return spin
}

// Update replaces the text next to the spinner.
func (s *Spinner) Update(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.text = text
	if s.done != nil {
		s.drawLocked()
	}
}

// Status returns the text next to the spinner.
func (s *Spinner) Status() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.text
}

// Stop ends the animation and replaces the line with line, unless it is
// empty.
func (s *Spinner) Stop(line string) {
	if s.done != nil {
		close(s.done)
		<-s.stopped

		_, _ = fmt.Fprint(s.out, "\r"+clearLine)
	}

	if line != "" {
		_, _ = fmt.Fprintln(s.out, s.indent+line)
	}
}

func (s *Spinner) animate() {
	defer close(s.stopped)

	ticker := time.NewTicker(spinnerInterval)
	defer ticker.Stop()

	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
			s.draw()
		}
	}
}

func (s *Spinner) draw() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.drawLocked()
}

func (s *Spinner) drawLocked() {
	frame := s.style.render(lipgloss.NewStyle().Foreground(lipgloss.Magenta), spinnerFrames[s.frame%len(spinnerFrames)])
	s.frame++

	_, _ = fmt.Fprintf(s.out, "\r%s%s %s%s", s.indent, frame, s.text, clearLine)
}

// clearLine erases the rest of a redrawn line.
const clearLine = "\x1b[K"
