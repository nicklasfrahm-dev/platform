package content

import (
	"bytes"
	"fmt"

	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/styles"
	"github.com/yuin/goldmark"
	highlighting "github.com/yuin/goldmark-highlighting/v2"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
)

const (
	// lightStyle and darkStyle are the chroma styles of code in the light and
	// dark color scheme.
	lightStyle = "github"
	darkStyle  = "github-dark"
)

// Renderer renders Markdown to HTML. Raw HTML and dangerous links, such as
// javascript: URLs, are left out, and code is highlighted with the classes
// of HighlightCSS. It is safe for concurrent use.
type Renderer struct {
	markdown goldmark.Markdown
}

// NewRenderer creates a renderer for GitHub Flavored Markdown with footnotes
// and anchors on headings.
func NewRenderer() *Renderer {
	return &Renderer{
		markdown: goldmark.New(
			goldmark.WithExtensions(
				extension.GFM,
				extension.Footnote,
				extension.Typographer,
				highlighting.NewHighlighting(
					highlighting.WithStyle(lightStyle),
					highlighting.WithFormatOptions(chromahtml.WithClasses(true)),
				),
			),
			goldmark.WithParserOptions(parser.WithAutoHeadingID()),
		),
	}
}

// Render renders Markdown to HTML.
func (r *Renderer) Render(source string) (string, error) {
	var buffer bytes.Buffer

	err := r.markdown.Convert([]byte(source), &buffer)
	if err != nil {
		return "", fmt.Errorf("failed to render Markdown: %w", err)
	}

	return buffer.String(), nil
}

// HighlightCSS returns the stylesheet of highlighted code, which follows the
// color scheme. Each style only applies in its scheme, as the dark style
// leaves out classes that the light style colors.
func HighlightCSS() ([]byte, error) {
	formatter := chromahtml.New(chromahtml.WithClasses(true))

	var buffer bytes.Buffer

	buffer.WriteString("/* Generated from the chroma styles " + lightStyle + " and " + darkStyle + ". */\n")
	buffer.WriteString("@media not (prefers-color-scheme: dark) {\n")

	err := formatter.WriteCSS(&buffer, styles.Get(lightStyle))
	if err != nil {
		return nil, fmt.Errorf("failed to write light highlighting: %w", err)
	}

	buffer.WriteString("}\n@media (prefers-color-scheme: dark) {\n")

	err = formatter.WriteCSS(&buffer, styles.Get(darkStyle))
	if err != nil {
		return nil, fmt.Errorf("failed to write dark highlighting: %w", err)
	}

	buffer.WriteString("}\n")

	return buffer.Bytes(), nil
}
