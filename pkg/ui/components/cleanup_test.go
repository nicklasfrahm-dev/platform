package components_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
)

func TestCleanupPreview(t *testing.T) {
	t.Parallel()

	matches := make([]components.CleanupMatch, 0, 12)
	for i := range 12 {
		matches = append(matches, components.CleanupMatch{Artifact: "images/app-" + strconv.Itoa(i)})
	}

	tests := []struct {
		name    string
		matches []components.CleanupMatch
		problem string
		want    []string
		without []string
	}{
		{
			name:    "capped",
			matches: matches,
			want:    []string{`Matching artifacts <span class="tab-count">12</span>`, "images/app-9<", "and 2 more artifacts"},
			without: []string{"images/app-10<"},
		},
		{
			name:    "all listed",
			matches: matches[:3],
			want:    []string{`<span class="tab-count">3</span>`, "images/app-2<"},
			without: []string{"more artifact"},
		},
		{
			name:    "problem",
			problem: "invalid cleanup policy",
			want:    []string{"invalid cleanup policy"},
			without: []string{"tab-count"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var html strings.Builder

			err := components.CleanupPreview(test.matches, test.problem).Render(t.Context(), &html)
			if err != nil {
				t.Fatal(err)
			}

			for _, want := range test.want {
				if !strings.Contains(html.String(), want) {
					t.Fatalf("preview does not contain %q:\n%s", want, html.String())
				}
			}

			for _, unwanted := range test.without {
				if strings.Contains(html.String(), unwanted) {
					t.Fatalf("preview contains %q:\n%s", unwanted, html.String())
				}
			}
		})
	}
}
