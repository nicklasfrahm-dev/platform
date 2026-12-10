package cli

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/selfupdate"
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

			got := Styler{Color: test.color}.YAML(data)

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

// stripANSI removes the SGR escape sequences of colored text.
func stripANSI(text string) string {
	return ansiPattern.ReplaceAllString(text, "")
}

var ansiPattern = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func TestStylerProgress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		progress selfupdate.Progress
		want     string
	}{
		{
			name:     "start",
			progress: selfupdate.Progress{Total: 4 * mebibyte},
			want:     strings.Repeat("━", 30) + "    0%  0.0/4.0 MiB  0.0 MiB/s  ETA --",
		},
		{
			name:     "half cell",
			progress: selfupdate.Progress{Written: mebibyte, Total: 4 * mebibyte, Percent: 25, Speed: mebibyte},
			want:     strings.Repeat("━", 7) + "╸" + strings.Repeat("━", 22) + "   25%  1.0/4.0 MiB  1.0 MiB/s  ETA 3s",
		},
		{
			name:     "done",
			progress: selfupdate.Progress{Written: 4 * mebibyte, Total: 4 * mebibyte, Percent: 100, Speed: mebibyte},
			want:     strings.Repeat("━", 30) + "  100%  4.0/4.0 MiB  1.0 MiB/s  ETA 0s",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := Styler{Color: true}.Progress(test.progress)
			if !strings.Contains(got, "\x1b[") {
				t.Fatalf("got %q, want it to be colored", got)
			}

			if plain := stripANSI(got); plain != test.want {
				t.Fatalf("got %q, want %q", plain, test.want)
			}
		})
	}
}

func TestStylerOutput(t *testing.T) {
	t.Parallel()

	got := Styler{}.Output("error: one\nerror: two\n", "    ")
	if want := "    error: one\n    error: two\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSpinnerWithoutTerminal(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	spin := StartSpinner(&out, "  ", "working")
	spin.Update("still working")

	if got := spin.Status(); got != "still working" {
		t.Fatalf("got status %q, want %q", got, "still working")
	}

	spin.Stop("done")

	if got, want := out.String(), "  done\n"; got != want {
		t.Fatalf("got %q, want only the outcome %q", got, want)
	}
}
