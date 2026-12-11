package components

import (
	"fmt"
	"html"
	"net/url"
	"strconv"
	"strings"

	"github.com/a-h/templ"
	"github.com/nicklasfrahm-dev/platform/pkg/apidocs"
)

const (
	// DocsURL is the overview of the API reference.
	DocsURL templ.SafeURL = "/docs/"
	// SchemaPrefix marks schemas as active in the navigation of the API
	// reference, as operations are active by their ID.
	SchemaPrefix = "schema:"
	// LanguageSync is the sync key of the tabs that select the language of
	// request samples.
	LanguageSync = "language"
	// SamplesID identifies the request samples, which Try it replaces.
	SamplesID = "request-samples"
)

// OperationURL returns the API reference of an operation.
func OperationURL(id string) templ.SafeURL {
	return templ.URL("/docs/operations/" + url.PathEscape(id))
}

// SamplesURL renders the request samples of an operation with the values
// posted by its Try it form.
func SamplesURL(id string) templ.SafeURL {
	return templ.URL("/docs/operations/" + url.PathEscape(id) + "/samples")
}

// SchemaURL returns the API reference of a component schema.
func SchemaURL(name string) templ.SafeURL {
	return templ.URL("/docs/schemas/" + url.PathEscape(name))
}

// OperationTitle names an operation by its summary without the trailing
// period, or by its ID.
func OperationTitle(operation apidocs.Operation) string {
	if operation.Summary == "" {
		return operation.ID
	}

	return strings.TrimSuffix(operation.Summary, ".")
}

// paragraphs splits text at blank lines and joins the lines of every
// paragraph, as YAML block scalars keep the line breaks of the source.
func paragraphs(text string) []string {
	var result []string

	for paragraph := range strings.SplitSeq(strings.TrimSpace(text), "\n\n") {
		joined := strings.Join(strings.Fields(paragraph), " ")
		if joined != "" {
			result = append(result, joined)
		}
	}

	return result
}

func boolString(b bool) string {
	return strconv.FormatBool(b)
}

func sampleIDs(samples []apidocs.Sample) []string {
	ids := make([]string, 0, len(samples))
	for _, sample := range samples {
		ids = append(ids, sample.Language.ID)
	}

	return ids
}

func sampleLabels(samples []apidocs.Sample) []string {
	labels := make([]string, 0, len(samples))
	for _, sample := range samples {
		labels = append(labels, sample.Language.Label)
	}

	return labels
}

// responseExamples returns the examples of all responses.
func responseExamples(responses []apidocs.Response) []apidocs.Example {
	var examples []apidocs.Example
	for _, response := range responses {
		examples = append(examples, response.Examples...)
	}

	return examples
}

func exampleIDs(examples []apidocs.Example) []string {
	ids := make([]string, 0, len(examples))
	for _, example := range examples {
		ids = append(ids, example.ID)
	}

	return ids
}

func exampleLabels(examples []apidocs.Example) []string {
	labels := make([]string, 0, len(examples))
	for _, example := range examples {
		labels = append(labels, example.Label)
	}

	return labels
}

// JSON renders highlighted JSON.
//
//nolint:ireturn // Components are defined by templ.
func JSON(src string) templ.Component {
	return highlighted("docs-code", apidocs.HighlightJSON(src))
}

// Code renders a highlighted request sample in a language, such as curl.
//
//nolint:ireturn // Components are defined by templ.
func Code(src, language string) templ.Component {
	return highlighted("docs-code", apidocs.Highlight(src, language))
}

// YAML renders a highlighted YAML file, such as a kubeconfig.
//
//nolint:ireturn // Components are defined by templ.
func YAML(src string) templ.Component {
	return highlighted("code-block", apidocs.Highlight(src, "yaml"))
}

// highlighted renders tokens in a code block with the given class. It is
// rendered in Go, as templ would not keep the whitespace between the tokens.
//
//nolint:ireturn // Components are defined by templ.
func highlighted(class string, tokens []apidocs.Token) templ.Component {
	var code strings.Builder

	fmt.Fprintf(&code, `<pre class="%s"><code>`, html.EscapeString(class))

	for _, token := range tokens {
		text := html.EscapeString(token.Text)

		if token.Kind == apidocs.TokenPlain {
			code.WriteString(text)

			continue
		}

		fmt.Fprintf(&code, `<span class="tok-%s">%s</span>`, token.Kind, text)
	}

	code.WriteString(`</code></pre>`)

	return templ.Raw(code.String())
}
