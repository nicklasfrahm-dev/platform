package talos

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// ErrNotInPath is returned if a required command is not installed.
var ErrNotInPath = errors.New("not found in PATH")

// Runner runs commands, such as talosctl.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) error
}

// ExecRunner runs commands as processes. Their output is captured and only
// returned with the error of a command that fails, as a *CommandError.
type ExecRunner struct{}

// Run runs the command name with args until it exits or ctx is done.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) error {
	//nolint:gosec // The commands are chosen by the callers, not by input.
	output, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return &CommandError{Name: name, Output: strings.TrimSpace(string(output)), Err: err}
	}

	return nil
}

// CommandError is the error of a command that failed, with its output.
type CommandError struct {
	// Name is the name of the command, such as talosctl.
	Name string
	// Output is the output of the command, which usually tells why it
	// failed.
	Output string
	// Err is the error of the process.
	Err error
}

// Error tells how the command failed, without its output.
func (e *CommandError) Error() string {
	if exitErr, ok := errors.AsType[*exec.ExitError](e.Err); ok {
		return fmt.Sprintf("%s exited with code %d", e.Name, exitErr.ExitCode())
	}

	return fmt.Sprintf("%s failed: %v", e.Name, e.Err)
}

// Unwrap returns the error of the process.
func (e *CommandError) Unwrap() error {
	return e.Err
}

// LookPath returns an error if one of the commands is not installed.
func LookPath(names ...string) error {
	for _, name := range names {
		_, err := exec.LookPath(name)
		if err != nil {
			return fmt.Errorf("%s %w", name, ErrNotInPath)
		}
	}

	return nil
}
