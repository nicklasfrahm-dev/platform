package ui_test

import (
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/ui"
)

func TestSearch(t *testing.T) {
	t.Parallel()

	pages := []string{`href="/app/"`, `href="/app/services"`, `href="/app/settings"`, `href="/docs/"`}
	resources := []string{
		`href="/app/services/dex"`,
		`href="/app/charts/dex"`,
		`href="/app/clusters/cph02"`,
		`href="/app/machines/alpaca"`,
	}

	tests := []struct {
		name      string
		tasks     ui.TaskService
		artifacts ui.ArtifactService
		want      []string
		unwanted  []string
	}{
		{
			name:      "all resources",
			tasks:     newFakeTasks(),
			artifacts: fakeArtifacts{},
			want: append(append(pages, resources...),
				`href="/app/registry/charts/dex"`, `href="/app/tasks/`+doneTask+`"`,
				// Machines are also found by the clusters and hostnames of their nodes.
				`data-search="alpaca lenovo m720q machine cph02 alpaca.example.com"`),
		},
		{
			name:      "unconfigured registry and tasks",
			tasks:     &fakeTasks{},
			artifacts: registry.Unconfigured{},
			want:      append(pages, resources...),
			unwanted:  []string{`href="/app/registry/`, `href="/app/tasks/`},
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			server, _, _ := newTestRouterWith(t, testCase.tasks, testCase.artifacts)

			body := get(t, server.URL+"/app/search")
			for _, want := range testCase.want {
				if !strings.Contains(body, want) {
					t.Errorf("search results do not contain %s:\n%s", want, body)
				}
			}

			for _, unwanted := range testCase.unwanted {
				if strings.Contains(body, unwanted) {
					t.Errorf("search results contain %s:\n%s", unwanted, body)
				}
			}
		})
	}
}

func TestSearchPalette(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	// Every page can open the palette, which lists the pages before it loads
	// the resources.
	body := get(t, server.URL+"/app/services")
	for _, want := range []string{
		`data-search-open`,
		`data-search-palette data-search-url="/app/search"`,
		`href="/app/release-notes" data-search-result`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page does not contain %s:\n%s", want, body)
		}
	}
}
