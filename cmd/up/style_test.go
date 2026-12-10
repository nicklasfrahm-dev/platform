package main

import (
	"strings"
	"testing"
)

func TestStylerYAML(t *testing.T) {
	t.Parallel()

	data := []byte("name: prd\nport: 8080\n")

	tests := []struct {
		name     string
		color    bool
		wantText []string
	}{
		{name: "plain", color: false, wantText: []string{string(data)}},
		{name: "colored", color: true, wantText: []string{"\x1b[35mname\x1b[0m", "╭", "╰"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := styler{color: test.color}.yaml(data)

			for _, want := range test.wantText {
				if !strings.Contains(got, want) {
					t.Fatalf("got %q, want it to contain %q", got, want)
				}
			}

			if !test.color && got != string(data) {
				t.Fatalf("got %q, want the YAML as is", got)
			}
		})
	}
}
