// Package cli provides what the commands of up share to talk to humans: the
// styles of the output, spinners, errors with hints and the detection of
// terminals.
package cli

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/formatters"
	"github.com/alecthomas/chroma/v2/lexers"

	"github.com/nicklasfrahm-dev/platform/pkg/selfupdate"
)

// brandColor is the color of up, #e91e63, like the end of the banner.
const brandColor = "#e91e63"

// Styler styles the output of the client on terminals that accept colors,
// and returns the text as is otherwise, so that pipes get plain text. Besides
// the forms, it only uses the 16 colors of the terminal, which its theme
// adapts to light and dark backgrounds.
type Styler struct {
	Color bool
}

// NewStyler returns a Styler for the output to writer.
func NewStyler(writer io.Writer) Styler {
	return Styler{Color: UseColor(writer)}
}

// Name quotes the Name of a server and highlights it.
func (s Styler) Name(text string) string {
	return s.render(lipgloss.NewStyle().Foreground(lipgloss.Magenta).Bold(true), strconv.Quote(text))
}

// Link highlights a URL and makes it clickable on terminals that support
// hyperlinks.
func (s Styler) Link(target string) string {
	return s.render(lipgloss.NewStyle().Foreground(lipgloss.Cyan).Hyperlink(target), target)
}

// Command shows a Command to run. Without colors, it is quoted in backticks.
func (s Styler) Command(text string) string {
	if !s.Color {
		return "`" + text + "`"
	}

	return lipgloss.NewStyle().Foreground(lipgloss.Cyan).Render(text)
}

// Bold emphasizes text.
func (s Styler) Bold(text string) string {
	return s.render(lipgloss.NewStyle().Bold(true), text)
}

// Muted dims text of secondary importance.
func (s Styler) Muted(text string) string {
	return s.render(lipgloss.NewStyle().Foreground(lipgloss.BrightBlack), text)
}

// Success marks text as the outcome of a command that succeeded.
func (s Styler) Success(text string) string {
	if !s.Color {
		return text
	}

	return lipgloss.NewStyle().Foreground(lipgloss.Green).Bold(true).Render("✓") + " " + text
}

// Failure marks text as the outcome of a step that failed.
func (s Styler) Failure(text string) string {
	if !s.Color {
		return text
	}

	return lipgloss.NewStyle().Foreground(lipgloss.Red).Bold(true).Render("✗") + " " + text
}

// Output dims the Output of a command and indents each of its lines by
// indent, so that it reads as the details of the line above.
func (s Styler) Output(text, indent string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for index, line := range lines {
		lines[index] = indent + s.Muted(line)
	}

	return strings.Join(lines, "\n") + "\n"
}

// Warning frames body below title as a Warning. It ends with a blank line.
func (s Styler) Warning(title, body string) string {
	if !s.Color {
		return "WARNING: " + title + "\n\n" + body + "\n\n"
	}

	head := lipgloss.NewStyle().Foreground(lipgloss.Yellow).Bold(true).Render("⚠ " + title)

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Yellow).
		Padding(0, 1).
		Render(head+"\n\n"+body) + "\n\n"
}

// progressWidth is the number of cells of a progress bar, which fill up in
// halves.
const (
	progressWidth = 30
	halvesPerCell = 2
)

// mebibyte is the unit of the sizes shown by a progress bar.
const mebibyte = 1 << 20

// Progress renders the Progress of a download as a bar in the color of up,
// with half cells, followed by the percentage, the size, the speed and the
// remaining time, such as:
//
//	━━━━━━━━━━━━━━━╸━━━━━━━━━━━━━━  52%  3.6/6.9 MiB  1.8 MiB/s  ETA 2s
func (s Styler) Progress(progress selfupdate.Progress) string {
	const full = 100

	halves := min(progress.Percent, full) * progressWidth * halvesPerCell / full
	filled := strings.Repeat("━", halves/halvesPerCell)
	empty := progressWidth - halves/halvesPerCell

	if halves%halvesPerCell == 1 {
		filled += "╸"
		empty--
	}

	bar := s.render(lipgloss.NewStyle().Foreground(lipgloss.Magenta), filled) +
		s.render(lipgloss.NewStyle().Foreground(lipgloss.BrightBlack), strings.Repeat("━", empty))
	stats := fmt.Sprintf("%.1f/%.1f MiB  %.1f MiB/s  ETA %s", float64(progress.Written)/mebibyte,
		float64(progress.Total)/mebibyte, progress.Speed/mebibyte, progress.ETA())

	return bar + "  " + s.Bold(fmt.Sprintf("%3d%%", progress.Percent)) + "  " + s.Muted(stats)
}

// YAML highlights the YAML document data and frames it.
func (s Styler) YAML(data []byte) string {
	if !s.Color {
		return string(data)
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.BrightBlack).
		Padding(0, 1).
		Render(strings.TrimRight(highlightYAML(string(data)), "\n")) + "\n"
}

// render applies style to text if colors are accepted.
func (s Styler) render(style lipgloss.Style, text string) string {
	if !s.Color {
		return text
	}

	return style.Render(text)
}

// highlightYAML colors the tokens of the YAML document data with the colors
// of the terminal. It returns data as is if it cannot be highlighted.
func highlightYAML(data string) string {
	lexer := lexers.Get("yaml")
	if lexer == nil {
		return data
	}

	iterator, err := lexer.Tokenise(nil, data)
	if err != nil {
		return data
	}

	var out strings.Builder

	err = formatters.TTY16.Format(&out, yamlStyle(), iterator)
	if err != nil {
		return data
	}

	return out.String()
}

// yamlStyle colors YAML with the 16 colors of the terminal. Plain text keeps
// the color of the terminal, so that it is readable on any background.
func yamlStyle() *chroma.Style {
	const (
		key      = "#ansipurple"
		text     = "#ansidarkgreen"
		constant = "#ansiteal"
		syntax   = "#ansidarkgray"
	)

	return chroma.MustNewStyle("up", chroma.StyleEntries{
		chroma.NameTag:         key,
		chroma.LiteralString:   text,
		chroma.LiteralNumber:   constant,
		chroma.LiteralDate:     constant,
		chroma.KeywordConstant: constant,
		chroma.Comment:         syntax,
		chroma.Punctuation:     syntax,
	})
}

// FormTheme is the theme of charm, but in the color of up.
func FormTheme(isDark bool) *huh.Styles {
	theme := huh.ThemeCharm(isDark)
	brand := lipgloss.Color(brandColor)

	theme.Focused.Base = theme.Focused.Base.BorderForeground(brand)
	theme.Focused.Card = theme.Focused.Base
	theme.Focused.Title = theme.Focused.Title.Foreground(brand)
	theme.Focused.NoteTitle = theme.Focused.NoteTitle.Foreground(brand)
	theme.Focused.SelectSelector = theme.Focused.SelectSelector.Foreground(brand)
	theme.Focused.NextIndicator = theme.Focused.NextIndicator.Foreground(brand)
	theme.Focused.PrevIndicator = theme.Focused.PrevIndicator.Foreground(brand)
	theme.Focused.FocusedButton = theme.Focused.FocusedButton.Background(brand)
	theme.Focused.Next = theme.Focused.FocusedButton
	theme.Focused.TextInput.Cursor = theme.Focused.TextInput.Cursor.Foreground(brand)
	theme.Focused.TextInput.Prompt = theme.Focused.TextInput.Prompt.Foreground(brand)

	// Blurred fields look like focused ones without the border, like in the
	// theme of charm.
	theme.Blurred = theme.Focused
	theme.Blurred.Base = theme.Focused.Base.BorderStyle(lipgloss.HiddenBorder())
	theme.Blurred.Card = theme.Blurred.Base
	theme.Blurred.NextIndicator = lipgloss.NewStyle()
	theme.Blurred.PrevIndicator = lipgloss.NewStyle()

	theme.Group.Title = theme.Focused.Title
	theme.Group.Description = theme.Focused.Description

	return theme
}
