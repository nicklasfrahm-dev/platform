package version

import (
	"testing"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/clienttest"
	"github.com/nicklasfrahm-dev/platform/pkg/version"
)

func TestVersionCommand(t *testing.T) {
	t.Parallel()

	out, err := run(t, "")
	if err != nil {
		t.Fatal(err)
	}

	if want := version.String() + "\n"; out != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}

// run executes the command with args and stdin and returns its output.
func run(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()

	return clienttest.Run(t, RootCommand(), stdin, args...)
}
