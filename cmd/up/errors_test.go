package main

import (
	"errors"
	"fmt"
	"testing"
)

var errBoom = errors.New("boom")

func TestFormatError(t *testing.T) {
	t.Parallel()

	hinted := newCLIError(errBoom).WithHint("are you authenticated?")

	tests := []struct {
		name  string
		err   error
		color bool
		want  string
	}{
		{name: "plain error", err: errBoom, want: "Error: Boom.\n"},
		{name: "without hint", err: newCLIError(errBoom), want: "Error: Boom.\n"},
		{name: "with hint", err: hinted, want: "Error: Boom.\nHint: Are you authenticated?\n"},
		{
			name: "wrapped",
			err:  fmt.Errorf("failed to do something: %w", hinted),
			want: "Error: Failed to do something: boom.\nHint: Are you authenticated?\n",
		},
		{
			name: "hint below error without hint",
			err:  newCLIError(fmt.Errorf("outer: %w", hinted)),
			want: "Error: Outer: boom.\nHint: Are you authenticated?\n",
		},
		{
			name: "outermost hint wins",
			err:  newCLIError(fmt.Errorf("outer: %w", hinted)).WithHint("Run `up login`."),
			want: "Error: Outer: boom.\nHint: Run `up login`.\n",
		},
		{
			name: "punctuation kept",
			err:  errors.New("is the server up?"), //nolint:err113 // A one-off error of the test.
			want: "Error: Is the server up?\n",
		},
		{
			name:  "colored",
			err:   hinted,
			color: true,
			want:  ansiRed + "Error:" + ansiOff + " Boom.\n" + ansiGrey + "Hint:" + ansiOff + " Are you authenticated?\n",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := formatError(test.err, test.color)
			if got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestCLIErrorUnwraps(t *testing.T) {
	t.Parallel()

	err := fmt.Errorf("failed: %w", newCLIError(errBoom).WithHint("Are you authenticated?"))

	if !errors.Is(err, errBoom) {
		t.Fatalf("errors.Is(%v, errBoom) = false, want true", err)
	}
}
