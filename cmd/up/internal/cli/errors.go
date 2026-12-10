package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ansiRed and ansiGrey color the labels of errors and hints on terminals.
const (
	ansiRed  = "\x1b[31m"
	ansiGrey = "\x1b[90m"
	ansiOff  = "\x1b[0m"
)

// Error is an error of the command line. Besides its message, it may carry
// a hint that tells the user how to resolve it. Wrapping it keeps the hint.
type Error struct {
	err  error
	hint string
}

// NewError wraps err in an Error without a hint.
func NewError(err error) *Error {
	return &Error{err: err}
}

// WithHint returns a copy of the error that suggests hint to the user.
func (e *Error) WithHint(hint string) *Error {
	return &Error{err: e.err, hint: hint}
}

// Error returns the message of the wrapped error, without the hint.
func (e *Error) Error() string {
	return e.err.Error()
}

// Unwrap returns the wrapped error, so that errors.Is and errors.As see it.
func (e *Error) Unwrap() error {
	return e.err
}

// Hint returns the hint of the error, or an empty string if it has none.
func (e *Error) Hint() string {
	return e.hint
}

// FormatError renders err for humans: its message, followed by the hint of
// the outermost Error in its chain that has one, both as sentences. The
// labels are colored if color is true.
func FormatError(err error, color bool) string {
	var out strings.Builder

	out.WriteString(colorize("Error:", ansiRed, color))
	out.WriteString(" ")
	out.WriteString(Sentence(err.Error()))
	out.WriteString("\n")

	hint := HintOf(err)
	if hint != "" {
		out.WriteString(colorize("Hint:", ansiGrey, color))
		out.WriteString(" ")
		out.WriteString(Sentence(hint))
		out.WriteString("\n")
	}

	return out.String()
}

// PrintError writes err to writer for humans, colored if writer is a
// terminal that accepts colors.
func PrintError(writer io.Writer, err error) {
	_, _ = fmt.Fprint(writer, FormatError(err, UseColor(writer)))
}

// HintOf returns the hint of the outermost Error in the chain of err that
// has one.
func HintOf(err error) string {
	for err != nil {
		var cliErr *Error
		if !errors.As(err, &cliErr) {
			return ""
		}

		if cliErr.hint != "" {
			return cliErr.hint
		}

		err = cliErr.err
	}

	return ""
}

// Sentence turns text, such as the lowercase message of an error, into a
// Sentence that starts with an uppercase letter and ends with punctuation.
func Sentence(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return text
	}

	first, size := utf8.DecodeRuneInString(text)
	text = string(unicode.ToUpper(first)) + text[size:]

	if !strings.ContainsAny(text[len(text)-1:], ".!?") {
		text += "."
	}

	return text
}

// colorize wraps text in the ANSI escape code if color is true.
func colorize(text, code string, color bool) string {
	if !color {
		return text
	}

	return code + text + ansiOff
}
