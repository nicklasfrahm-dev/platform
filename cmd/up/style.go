package main

import (
	"io"
	"strconv"
	"strings"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/formatters"
	"github.com/alecthomas/chroma/v2/lexers"
)

// brandColor is the color of up, #e91e63, like the end of the banner.
const brandColor = "#e91e63"

// styler styles the output of the client on terminals that accept colors,
// and returns the text as is otherwise, so that pipes get plain text. Besides
// the forms, it only uses the 16 colors of the terminal, which its theme
// adapts to light and dark backgrounds.
type styler struct {
	color bool
}

// newStyler returns a styler for the output to writer.
func newStyler(writer io.Writer) styler {
	return styler{color: useColor(writer)}
}

// name quotes the name of a server and highlights it.
func (s styler) name(text string) string {
	return s.render(lipgloss.NewStyle().Foreground(lipgloss.Magenta).Bold(true), strconv.Quote(text))
}

// link highlights a URL and makes it clickable on terminals that support
// hyperlinks.
func (s styler) link(target string) string {
	return s.render(lipgloss.NewStyle().Foreground(lipgloss.Cyan).Hyperlink(target), target)
}

// command shows a command to run. Without colors, it is quoted in backticks.
func (s styler) command(text string) string {
	if !s.color {
		return "`" + text + "`"
	}

	return lipgloss.NewStyle().Foreground(lipgloss.Cyan).Render(text)
}

// bold emphasizes text.
func (s styler) bold(text string) string {
	return s.render(lipgloss.NewStyle().Bold(true), text)
}

// muted dims text of secondary importance.
func (s styler) muted(text string) string {
	return s.render(lipgloss.NewStyle().Foreground(lipgloss.BrightBlack), text)
}

// success marks text as the outcome of a command that succeeded.
func (s styler) success(text string) string {
	if !s.color {
		return text
	}

	return lipgloss.NewStyle().Foreground(lipgloss.Green).Bold(true).Render("✓") + " " + text
}

// warning frames body below title as a warning. It ends with a blank line.
func (s styler) warning(title, body string) string {
	if !s.color {
		return "WARNING: " + title + "\n\n" + body + "\n\n"
	}

	head := lipgloss.NewStyle().Foreground(lipgloss.Yellow).Bold(true).Render("⚠ " + title)

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Yellow).
		Padding(0, 1).
		Render(head+"\n\n"+body) + "\n\n"
}

// yaml highlights the YAML document data and frames it.
func (s styler) yaml(data []byte) string {
	if !s.color {
		return string(data)
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.BrightBlack).
		Padding(0, 1).
		Render(strings.TrimRight(highlightYAML(string(data)), "\n")) + "\n"
}

// render applies style to text if colors are accepted.
func (s styler) render(style lipgloss.Style, text string) string {
	if !s.color {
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

// formTheme is the theme of charm, but in the color of up.
func formTheme(isDark bool) *huh.Styles {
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
