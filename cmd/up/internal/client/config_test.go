package client

import (
	"testing"
)

func TestValidateServerName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		valid bool
	}{
		{name: "up.nicklasfrahm.dev", valid: true},
		{name: "localhost:8080", valid: true},
		{name: "[::1]:8080", valid: true},
		{name: "prd_2", valid: true},
		{name: ""},
		{name: ".hidden"},
		{name: "../evil"},
		{name: "a/b"},
		{name: `a\b`},
		{name: "with space"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := ValidateServerName(test.name)
			if test.valid != (err == nil) {
				t.Fatalf("got error %v, want valid %t", err, test.valid)
			}
		})
	}
}
