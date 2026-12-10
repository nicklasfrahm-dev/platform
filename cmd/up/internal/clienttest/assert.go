package clienttest

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
)

// privateMode is the mode of files that only the user may read.
const privateMode = 0o600

// AssertOutput checks that out contains all of want.
func AssertOutput(t *testing.T, out string, want []string) {
	t.Helper()

	for _, part := range want {
		if !strings.Contains(out, part) {
			t.Errorf("got output %q, want it to contain %q", out, part)
		}
	}
}

// AssertError checks that the message of err, or err as printed with its
// hint, contains want, or that there is none.
func AssertError(t *testing.T, err error, want string) {
	t.Helper()

	if want == "" {
		if err != nil {
			t.Fatal(err)
		}

		return
	}

	if err == nil || !strings.Contains(err.Error(), want) && !strings.Contains(cli.FormatError(err, false), want) {
		t.Fatalf("got error %v, want %q", err, want)
	}
}

// AssertPrivate checks that only the user may read the file at path.
func AssertPrivate(t *testing.T, path string) {
	t.Helper()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if mode := info.Mode().Perm(); mode != privateMode {
		t.Fatalf("got mode %o, want 600", mode)
	}
}

// Run executes cmd with args and stdin and returns its output. Like the root
// command of up, cmd neither prints its errors nor its usage, so that the
// output only holds what the command wrote.
func Run(t *testing.T, cmd *cobra.Command, stdin string, args ...string) (string, error) {
	t.Helper()

	var out bytes.Buffer

	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)

	err := cmd.Execute()

	return out.String(), err
}
