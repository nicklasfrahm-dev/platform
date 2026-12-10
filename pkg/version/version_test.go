package version_test

import (
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/version"
)

//nolint:paralleltest // The test cases share the injected tag.
func TestString(t *testing.T) {
	tests := []struct {
		name string
		tag  string
		want string
	}{
		{
			name: "injected tag",
			tag:  "v0.176.1",
			want: "v0.176.1",
		},
		{
			// Test binaries carry no main module version.
			name: "fallback without tag",
			tag:  "",
			want: "dev",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Cleanup(version.SetTag(test.tag))

			got := version.String()
			if got != test.want {
				t.Errorf("String() = %q, want %q", got, test.want)
			}
		})
	}
}
