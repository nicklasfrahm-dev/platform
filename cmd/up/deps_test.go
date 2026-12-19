package main

import (
	"os/exec"
	"strings"
	"testing"
)

// TestCLIWithoutScanner fails if the CLI links Trivy, which only the image
// links with the scanner tag, as it doubles the size of the binary that users
// download.
func TestCLIWithoutScanner(t *testing.T) {
	t.Parallel()

	output, err := exec.CommandContext(t.Context(), "go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list failed: %v", err)
	}

	for dep := range strings.SplitSeq(string(output), "\n") {
		if strings.HasPrefix(dep, "github.com/aquasecurity/") {
			t.Fatalf("the CLI links %s, which only builds with the scanner tag may link", dep)
		}
	}
}
