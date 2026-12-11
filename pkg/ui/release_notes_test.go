package ui_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/selfupdate"
)

// releaseURL is the page of the release that changed up.
const releaseURL = "https://github.com/owner/repo/releases/tag/v0.210.0"

// fakeReleases has a release that changed up and one that did not.
type fakeReleases struct{}

func (fakeReleases) Stable(context.Context) ([]selfupdate.Release, error) {
	return []selfupdate.Release{
		{
			Tag: "v0.210.0",
			URL: releaseURL,
			Notes: selfupdate.Notes{
				Features: []selfupdate.Change{
					{Scope: "up", Description: "show `release notes`", PullRequest: "#572"},
					{Scope: charts, Description: "add bin-packing chart"},
				},
			},
		},
		{
			Tag:   "v0.209.0",
			Notes: selfupdate.Notes{Fixes: []selfupdate.Change{{Scope: charts, Description: "expand RBAC"}}},
		},
	}, nil
}

func TestReleaseNotes(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	_, data := openStream(t, server.URL+"/app/events/release-notes").next(t, 1)

	for _, want := range []string{`href="` + releaseURL + `"`, `<code class="code">release notes</code>`, "#572"} {
		if !strings.Contains(data, want) {
			t.Fatalf("release notes do not contain %q:\n%s", want, data)
		}
	}

	for _, unwanted := range []string{"add bin-packing chart", "v0.209.0"} {
		if strings.Contains(data, unwanted) {
			t.Fatalf("release notes contain %q, which did not change up:\n%s", unwanted, data)
		}
	}
}
