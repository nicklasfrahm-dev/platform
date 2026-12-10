package config

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"charm.land/huh/v2"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/pkg/discovery"
)

var errEmptyServerURL = errors.New("server URL is required")

// prompter asks the user for input.
type prompter interface {
	// serverURL asks for the base URL of a server.
	serverURL(ctx context.Context) (string, error)
	// confirm asks a question that defaults to no. affirmative labels yes.
	confirm(ctx context.Context, question, affirmative string) (bool, error)
}

// newPrompter returns a terminal UI if stdin and out are terminals, and
// plain line-based prompts otherwise, such as for pipes. Terminals without a
// size cannot render the UI either.
//
//nolint:ireturn // Picks the prompts that the streams support.
func newPrompter(stdin io.Reader, out io.Writer) prompter {
	if cli.IsTerminal(stdin) && cli.TerminalWidth(out) > 0 {
		return &tuiPrompter{in: stdin, out: out}
	}

	return &linePrompter{input: bufio.NewReader(stdin), out: out}
}

// tuiPrompter asks with the forms of huh.
type tuiPrompter struct {
	in  io.Reader
	out io.Writer
}

func (p *tuiPrompter) serverURL(ctx context.Context) (string, error) {
	var raw string

	input := huh.NewInput().
		Title("Server URL").
		Description("Base URL of the up server to pull the configuration from.").
		Placeholder("https://up.example.com").
		Validate(validateServerURL).
		Value(&raw)

	err := p.run(ctx, input)
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(raw), nil
}

func (p *tuiPrompter) confirm(ctx context.Context, question, affirmative string) (bool, error) {
	var accepted bool

	confirm := huh.NewConfirm().
		Title(question).
		Affirmative(affirmative).
		Negative("Cancel").
		Value(&accepted)

	err := p.run(ctx, confirm)
	if err != nil {
		return false, err
	}

	return accepted, nil
}

// run shows a form of the fields.
func (p *tuiPrompter) run(ctx context.Context, fields ...huh.Field) error {
	err := huh.NewForm(huh.NewGroup(fields...)).
		WithTheme(huh.ThemeFunc(cli.FormTheme)).
		WithInput(p.in).
		WithOutput(p.out).
		RunWithContext(ctx)
	if err != nil {
		return fmt.Errorf("failed to prompt: %w", err)
	}

	return nil
}

// validateServerURL checks the URL of a server as it is typed.
func validateServerURL(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return errEmptyServerURL
	}

	_, err := discovery.ParseServerURL(raw)

	return err //nolint:wrapcheck // The form shows the error as is.
}

// linePrompter asks one line at a time.
type linePrompter struct {
	input *bufio.Reader
	out   io.Writer
}

func (p *linePrompter) serverURL(context.Context) (string, error) {
	return p.prompt("Server URL: ")
}

func (p *linePrompter) confirm(_ context.Context, question, _ string) (bool, error) {
	answer, err := p.prompt(question + " [y/N]: ")
	if err != nil {
		return false, err
	}

	switch strings.ToLower(answer) {
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

// prompt asks a question on out and returns the trimmed answer. It fails if
// the input ends before an answer, such as without a terminal.
func (p *linePrompter) prompt(question string) (string, error) {
	_, _ = fmt.Fprint(p.out, question)

	answer, err := p.input.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || answer == "") {
		_, _ = fmt.Fprintln(p.out)

		return "", fmt.Errorf("failed to read answer: %w", err)
	}

	return strings.TrimSpace(answer), nil
}
