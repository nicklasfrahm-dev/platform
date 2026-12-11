package selfupdate_test

import (
	"reflect"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/selfupdate"
)

// releaseNotes are release notes in the Markdown of semantic-release.
const releaseNotes = `# [0.189.0](https://github.com/owner/repo/compare/v0.188.1...v0.189.0) (2026-12-10)


### Features

* **up:** add secrets ([#541](https://github.com/o/r/issues/541)) ([198c6c9](https://github.com/o/r/commit/198c6c9))
* add ` + "`up whoami`" + ` ([0123456](https://github.com/o/r/commit/0123456))


### Bug Fixes

* **charts:** expand RBAC ([#540](https://github.com/o/r/issues/540)) ([abcdef0](https://github.com/o/r/commit/abcdef0))


### Reverts

* **up:** revert something ([#539](https://github.com/o/r/issues/539))
`

func TestParseNotes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		markdown string
		want     selfupdate.Notes
	}{
		{
			name:     "features and bug fixes",
			markdown: releaseNotes,
			want: selfupdate.Notes{
				Features: []selfupdate.Change{
					{
						Scope:          "up",
						Description:    "add secrets",
						PullRequest:    "#541",
						PullRequestURL: "https://github.com/o/r/issues/541",
					},
					{Description: "add `up whoami`"},
				},
				Fixes: []selfupdate.Change{
					{
						Scope:          "charts",
						Description:    "expand RBAC",
						PullRequest:    "#540",
						PullRequestURL: "https://github.com/o/r/issues/540",
					},
				},
			},
		},
		{
			name:     "no notes",
			markdown: "",
			want:     selfupdate.Notes{},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := selfupdate.ParseNotes(test.markdown)
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("ParseNotes() = %+v, want %+v", got, test.want)
			}

			if got.Empty() != (len(test.want.Features)+len(test.want.Fixes) == 0) {
				t.Fatalf("Empty() = %t for %+v", got.Empty(), got)
			}
		})
	}
}

func TestNotesSince(t *testing.T) {
	t.Parallel()

	releases := []selfupdate.Release{
		{Tag: "v0.181.0", Notes: selfupdate.Notes{Features: []selfupdate.Change{{Description: "c"}}}},
		{Tag: "v0.180.0", Notes: selfupdate.Notes{Fixes: []selfupdate.Change{{Description: "b"}}}},
		{Tag: "v0.179.0", Notes: selfupdate.Notes{Features: []selfupdate.Change{{Description: "a"}}}},
	}

	tests := []struct {
		name    string
		current string
		want    selfupdate.Notes
	}{
		{
			name:    "older release",
			current: "v0.179.0",
			want: selfupdate.Notes{
				Features: []selfupdate.Change{{Description: "c"}},
				Fixes:    []selfupdate.Change{{Description: "b"}},
			},
		},
		{
			name:    "build after a release",
			current: "v0.180.0-3-g0123456-dirty",
			want:    selfupdate.Notes{Features: []selfupdate.Change{{Description: "c"}}},
		},
		{
			name:    "latest release",
			current: "v0.181.0",
			want:    selfupdate.Notes{},
		},
		{
			name:    "development build",
			current: "dev",
			want:    selfupdate.Notes{Features: []selfupdate.Change{{Description: "c"}}},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := selfupdate.NotesSince(releases, test.current)
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("NotesSince() = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestScoped(t *testing.T) {
	t.Parallel()

	notes := selfupdate.ParseNotes(releaseNotes)

	scoped := notes.Scoped("up")
	if len(scoped.Features) != 1 || scoped.Features[0].Description != "add secrets" {
		t.Fatalf("Scoped() features = %+v, want only the change of up", scoped.Features)
	}

	if len(scoped.Fixes) != 0 {
		t.Fatalf("Scoped() fixes = %+v, want none", scoped.Fixes)
	}

	if len(notes.Features) != 2 {
		t.Fatalf("Scoped() modified the notes: %+v", notes.Features)
	}
}
