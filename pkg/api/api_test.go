package api_test

import (
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/api"
)

func TestLoad(t *testing.T) {
	t.Parallel()

	doc, err := api.Load(t.Context())
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	tags := make(map[string]bool)
	for _, tag := range doc.Tags {
		tags[tag.Name] = true
	}

	// The tag of an operation selects the package its server is generated
	// into, so every operation needs exactly one declared tag.
	for path, item := range doc.Paths.Map() {
		for method, operation := range item.Operations() {
			if len(operation.Tags) != 1 {
				t.Errorf("%s %s has tags %v, want exactly one", method, path, operation.Tags)

				continue
			}

			if !tags[operation.Tags[0]] {
				t.Errorf("%s %s has undeclared tag %q", method, path, operation.Tags[0])
			}
		}
	}
}
