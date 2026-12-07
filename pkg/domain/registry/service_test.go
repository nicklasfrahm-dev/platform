package registry_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/registry"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

const (
	// revision is the commit of the test configuration.
	revision = "abc"
	token    = "secret"
	gitURL   = "https://github.com/nicklasfrahm-dev/platform.git"
	dexChart = "charts/dex"
	upImage  = "images/up"
)

var errUnavailable = errors.New("unavailable")

// files is a repository that publishes the dex chart and the up service. It
// also refers to a package linked to another repository, to a package that
// does not exist and to images of other owners.
func files() fstest.MapFS {
	return fstest.MapFS{
		"charts/dex/Chart.yaml": {Data: []byte("name: dex\n")},
		"cmd/up/main.go":        {Data: []byte("package main\n")},
		"cmd/tool/main.go":      {Data: []byte("package main\n")},
		"deploy/services/up/00-base.yml": {
			Data: []byte("image:\n  repository: ghcr.io/nicklasfrahm-dev/images/up\n"),
		},
		"deploy/services/axon/00-base.yml": {Data: []byte("image: ghcr.io/nicklasfrahm-dev/axon:1.0.0\n")},
		"README.md": {Data: []byte(
			"Pull ghcr.io/nicklasfrahm-dev/images/up:0.124.0 or ghcr.io/nicklasfrahm-dev/gone@sha256:abc.\n" +
				"Charts are pushed to oci://ghcr.io/nicklasfrahm-dev/charts. See ghcr.io/siderolabs/imager.\n",
		)},
	}
}

type staticSource struct {
	repository string
	err        error
}

func (s staticSource) Snapshot(context.Context) (*configuration.Snapshot, error) {
	return &configuration.Snapshot{
		FS:       files(),
		Revision: configuration.Revision{Repository: s.repository, Commit: revision},
	}, s.err
}

type staticTokens struct {
	err error
}

func (s staticTokens) Token(context.Context) (string, error) {
	return token, s.err
}

// pkg returns a package of the nicklasfrahm-dev organization. The dex chart
// is linked to the platform repository, up is not linked to any repository
// and axon is linked to another repository.
func pkg(name string) string {
	switch name {
	case upImage:
		return `{
		  "name": "images/up",
		  "visibility": "public",
		  "html_url": "https://github.com/orgs/nicklasfrahm-dev/packages/container/package/images%2Fup",
		  "created_at": "2026-01-01T00:00:00Z",
		  "updated_at": "2026-12-06T22:59:52Z"
		}`
	case dexChart:
		return `{
		  "name": "charts/dex",
		  "visibility": "public",
		  "created_at": "2025-01-01T00:00:00Z",
		  "updated_at": "2026-12-05T23:47:38Z",
		  "repository": {"full_name": "nicklasfrahm-dev/Platform"}
		}`
	case "axon":
		return `{"name": "axon", "visibility": "public", "repository": {"full_name": "nicklasfrahm-dev/axon"}}`
	default:
		return ""
	}
}

// versions returns the versions of a package. They are not sorted by
// creation like in the GitHub API, to check that they are sorted.
func versions(name string) string {
	switch name {
	case upImage:
		return `[
		  {"name": "sha256:old", "created_at": "2026-12-01T00:00:00Z", "metadata": {"container": {"tags": ["0.123.0"]}}},
		  {"name": "sha256:new", "created_at": "2026-12-06T00:00:00Z",
		   "metadata": {"container": {"tags": ["0.124.0", "latest"]}}},
		  {"name": "sha256:arm64", "created_at": "2026-12-06T00:00:00Z", "metadata": {"container": {"tags": []}}}
		]`
	case dexChart:
		// Artifact Hub metadata is pushed after every release of a chart.
		return `[
		  {"name": "sha256:meta", "created_at": "2026-12-05T00:01:00Z",
		   "metadata": {"container": {"tags": ["artifacthub.io"]}}},
		  {"name": "sha256:dex", "created_at": "2026-12-05T00:00:00Z", "metadata": {"container": {"tags": ["1.2.0"]}}}
		]`
	default:
		return ""
	}
}

// newGitHub fakes the packages API of GitHub for the nicklasfrahm-dev
// organization as GitHub serves it to GitHub Apps: packages can be read by
// name, but not listed.
func newGitHub(t *testing.T) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if got := req.Header.Get("Authorization"); got != "Bearer "+token {
			writer.WriteHeader(http.StatusUnauthorized)

			return
		}

		owner, name, ok := strings.Cut(strings.TrimPrefix(req.URL.Path, "/orgs/"), "/packages/container/")
		if !ok {
			writer.WriteHeader(http.StatusBadRequest)
			_, _ = writer.Write([]byte(`{"message": "Invalid argument."}`))

			return
		}

		if owner != "nicklasfrahm-dev" {
			name = ""
		}

		body := pkg(name)
		if name, ok := strings.CutSuffix(name, "/versions"); ok {
			body = versions(name)
		}

		if body == "" {
			writer.WriteHeader(http.StatusNotFound)

			return
		}

		_, _ = writer.Write([]byte(body))
	}))
	t.Cleanup(server.Close)

	return server
}

func newService(t *testing.T, source registry.ConfigurationSource, tokens registry.TokenSource) *registry.Service {
	t.Helper()

	return registry.NewService(registry.NewRepository(source, tokens, newGitHub(t).URL+"/"))
}

func TestServiceList(t *testing.T) {
	t.Parallel()

	list, err := newService(t, staticSource{repository: gitURL}, staticTokens{}).List(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if list.APIVersion != meta.APIVersion || list.Kind != registry.KindArtifactList ||
		list.Metadata.ResourceVersion != revision {
		t.Fatalf("got %s %s at %q", list.APIVersion, list.Kind, list.Metadata.ResourceVersion)
	}

	// Only the packages linked to the repository are listed, sorted by name.
	if names := artifactNames(list.Items); !slices.Equal(names, []string{dexChart, upImage}) {
		t.Fatalf("got artifacts %v, want %v", names, []string{dexChart, upImage})
	}

	// The latest release is not the newest version of the chart.
	if got := list.Items[0].Status.LatestVersion; got != "1.2.0" {
		t.Fatalf("got latest version %q of %s, want 1.2.0", got, dexChart)
	}

	artifact := list.Items[1]
	checkArtifact(t, artifact)

	// Untagged versions are left out and the newest version comes first.
	checkVersions(t, artifact.Status.Versions, []string{"sha256:new", "sha256:old"}, []string{"0.124.0", "latest"})
}

// checkArtifact fails if the artifact does not describe the up image.
func checkArtifact(t *testing.T, artifact registry.Artifact) {
	t.Helper()

	if artifact.Kind != registry.KindArtifact ||
		artifact.Spec.Reference != "ghcr.io/nicklasfrahm-dev/images/up" ||
		artifact.Spec.Repository != "nicklasfrahm-dev/platform" || artifact.Status.Visibility != "public" ||
		!strings.HasSuffix(artifact.Status.URL, "images%2Fup") || artifact.Status.UpdatedAt.IsZero() ||
		artifact.Status.LatestVersion != "0.124.0" {
		t.Fatalf("unexpected artifact: %+v", artifact)
	}
}

func artifactNames(artifacts []registry.Artifact) []string {
	names := make([]string, 0, len(artifacts))
	for _, artifact := range artifacts {
		names = append(names, artifact.Metadata.Name)
	}

	return names
}

// checkVersions fails if versions do not have the given digests or the
// newest version does not have the given tags.
func checkVersions(t *testing.T, versions []registry.ArtifactVersion, digests, tags []string) {
	t.Helper()

	got := make([]string, 0, len(versions))
	for _, version := range versions {
		got = append(got, version.Digest)
	}

	if !slices.Equal(got, digests) {
		t.Fatalf("got versions %v, want %v", got, digests)
	}

	if !slices.Equal(versions[0].Tags, tags) {
		t.Fatalf("got tags %v, want %v", versions[0].Tags, tags)
	}
}

func TestServiceListUnknownOwner(t *testing.T) {
	t.Parallel()

	// None of the packages exist for another owner.
	list, err := newService(t, staticSource{repository: "https://github.com/nope/platform"}, staticTokens{}).
		List(t.Context())
	if err != nil || len(list.Items) != 0 {
		t.Fatalf("got %d artifacts and error %v, want none", len(list.Items), err)
	}
}

func TestServiceGet(t *testing.T) {
	t.Parallel()

	service := newService(t, staticSource{repository: gitURL}, staticTokens{})

	tests := []struct {
		name    string
		wantErr error
	}{
		{name: dexChart},
		{name: "axon", wantErr: registry.ErrNotFound},
		{name: "nope", wantErr: registry.ErrNotFound},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			artifact, err := service.Get(t.Context(), test.name)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("got error %v, want %v", err, test.wantErr)
			}

			if test.wantErr == nil && artifact.Metadata.Name != test.name {
				t.Fatalf("got artifact %q, want %q", artifact.Metadata.Name, test.name)
			}
		})
	}
}

func TestServiceErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		source  staticSource
		tokens  staticTokens
		wantErr error
	}{
		{name: "configuration unavailable", source: staticSource{err: errUnavailable}, wantErr: errUnavailable},
		{
			name:    "token unavailable",
			source:  staticSource{repository: gitURL},
			tokens:  staticTokens{err: errUnavailable},
			wantErr: errUnavailable,
		},
		{name: "not on GitHub", source: staticSource{repository: "https://gitlab.com/nicklasfrahm-dev/platform.git"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := newService(t, test.source, test.tokens).List(t.Context())
			if err == nil || (test.wantErr != nil && !errors.Is(err, test.wantErr)) {
				t.Fatalf("got error %v, want %v", err, test.wantErr)
			}
		})
	}
}

func TestRouter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		reader registry.Reader
		path   string
		status int
		want   string
	}{
		{
			name:   "list",
			reader: newService(t, staticSource{repository: gitURL}, staticTokens{}),
			path:   "/api/v1/artifacts",
			status: http.StatusOK,
			want:   "ghcr.io/nicklasfrahm-dev/charts/dex",
		},
		{
			name:   "get with an escaped slash",
			reader: newService(t, staticSource{repository: gitURL}, staticTokens{}),
			path:   "/api/v1/artifacts/charts%2Fdex",
			status: http.StatusOK,
			want:   `"name":"charts/dex"`,
		},
		{
			name:   "not found",
			reader: newService(t, staticSource{repository: gitURL}, staticTokens{}),
			path:   "/api/v1/artifacts/nope",
			status: http.StatusNotFound,
			want:   "artifact not found",
		},
		{
			name:   "not configured",
			reader: registry.Unconfigured{},
			path:   "/api/v1/artifacts",
			status: http.StatusServiceUnavailable,
			want:   "GitHub App",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			mux := http.NewServeMux()
			registry.NewRouter(test.reader).Register(mux)

			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, test.path, nil))

			if recorder.Code != test.status || !strings.Contains(recorder.Body.String(), test.want) {
				t.Fatalf("got %d %s, want %d containing %q", recorder.Code, recorder.Body.String(), test.status, test.want)
			}

			if !json.Valid(recorder.Body.Bytes()) {
				t.Fatalf("got invalid JSON %s", recorder.Body.String())
			}
		})
	}
}
