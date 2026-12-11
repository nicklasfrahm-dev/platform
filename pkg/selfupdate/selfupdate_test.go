package selfupdate_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/selfupdate"
)

const asset = "up-linux-amd64"

// stable is the tag of the latest stable release in the tests.
const stable = "v0.179.0"

func TestLatest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		releases string
		wantTag  string
		wantErr  error
	}{
		{
			name: "highest stable release with the asset",
			releases: `[
				{"tag_name": "v0.181.0", "assets": [{"name": "other-linux-amd64"}]},
				{"tag_name": "v0.180.0-rc.1", "assets": [{"name": "up-linux-amd64"}]},
				{"tag_name": "v0.179.0", "assets": [{"name": "up-linux-amd64"}]},
				{"tag_name": "v0.178.0", "assets": [{"name": "up-linux-amd64"}]}
			]`,
			wantTag: stable,
		},
		{
			name: "drafts and pre-releases",
			releases: `[
				{"tag_name": "v0.181.0", "draft": true, "assets": [{"name": "up-linux-amd64"}]},
				{"tag_name": "v0.180.0", "prerelease": true, "assets": [{"name": "up-linux-amd64"}]},
				{"tag_name": "v0.179.0", "assets": [{"name": "up-linux-amd64"}]}
			]`,
			wantTag: stable,
		},
		{
			name: "unordered releases",
			releases: `[
				{"tag_name": "v0.178.0", "assets": [{"name": "up-linux-amd64"}]},
				{"tag_name": "v0.179.0", "assets": [{"name": "up-linux-amd64"}]}
			]`,
			wantTag: stable,
		},
		{
			name:     "no release with the asset",
			releases: `[{"tag_name": "v0.179.0", "assets": [{"name": "up-darwin-arm64"}]}]`,
			wantErr:  selfupdate.ErrNoRelease,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			release, err := releasesServer(t, test.releases).Latest(t.Context(), asset)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("Latest() error = %v, want %v", err, test.wantErr)
			}

			if release.Tag != test.wantTag {
				t.Fatalf("Latest() tag = %q, want %q", release.Tag, test.wantTag)
			}
		})
	}
}

// releasesServer returns a client of a server that lists releases.
func releasesServer(t *testing.T, releases string) *selfupdate.Client {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/repos/owner/repo/releases" {
			http.NotFound(writer, req)

			return
		}

		_, _ = io.WriteString(writer, releases)
	}))
	t.Cleanup(server.Close)

	return selfupdate.NewClient(server.URL, "owner/repo", "test", server.Client())
}

func TestLatestUnexpectedStatus(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(server.Close)

	client := selfupdate.NewClient(server.URL, "owner/repo", "test", server.Client())

	_, err := client.Latest(t.Context(), asset)
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("Latest() error = %v, want the status", err)
	}
}

func TestReleases(t *testing.T) {
	t.Parallel()

	releases, err := releasesServer(t, `[
		{"tag_name": "v0.178.0", "assets": [{"name": "up-linux-amd64"}]},
		{"tag_name": "v0.180.0", "assets": [{"name": "other-linux-amd64"}]},
		{"tag_name": "v0.179.0", "body": "### Features\n\n* **up:** add notes\n", "assets": [{"name": "up-linux-amd64"}]}
	]`).Releases(t.Context(), asset)
	if err != nil {
		t.Fatal(err)
	}

	tags := make([]string, 0, len(releases))
	for _, release := range releases {
		tags = append(tags, release.Tag)
	}

	if got, want := strings.Join(tags, ","), "v0.179.0,v0.178.0"; got != want {
		t.Fatalf("Releases() tags = %s, want %s", got, want)
	}

	if features := releases[0].Notes.Features; len(features) != 1 || features[0].Description != "add notes" {
		t.Fatalf("Releases() features = %+v, want the parsed notes", features)
	}
}

func TestNewer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		current string
		latest  string
		want    bool
	}{
		{current: "v0.178.0", latest: stable, want: true},
		{current: stable, latest: stable, want: false},
		{current: "v0.180.0", latest: stable, want: false},
		{current: "v0.178.0-3-g0123456-dirty", latest: stable, want: true},
		{current: "v0.179.0-3-g0123456-dirty", latest: stable, want: false},
		{current: "dev", latest: stable, want: false},
		{current: "0123456", latest: stable, want: false},
		{current: stable, latest: "bogus", want: false},
	}

	for _, test := range tests {
		t.Run(test.current+"/"+test.latest, func(t *testing.T) {
			t.Parallel()

			if got := selfupdate.Newer(test.current, test.latest); got != test.want {
				t.Fatalf("Newer(%q, %q) = %v, want %v", test.current, test.latest, got, test.want)
			}
		})
	}
}

func TestInstall(t *testing.T) {
	t.Parallel()

	binary := []byte("#!/bin/sh\necho up\n")
	sum := sha256.Sum256(binary)

	tests := []struct {
		name    string
		digest  string
		wantErr error
	}{
		{name: "matching digest", digest: "sha256:" + hex.EncodeToString(sum[:])},
		{name: "without digest", digest: ""},
		{
			name:    "mismatching digest",
			digest:  "sha256:" + strings.Repeat("0", sha256.Size*2),
			wantErr: selfupdate.ErrDigestMismatch,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				_, _ = writer.Write(binary)
			}))
			t.Cleanup(server.Close)

			dir := t.TempDir()
			path := filepath.Join(dir, "bin", "up")
			client := selfupdate.NewClient(server.URL, "owner/repo", "test", server.Client())

			var progress bytes.Buffer

			err := client.Install(t.Context(), selfupdate.Asset{
				Name:   asset,
				URL:    server.URL + "/" + asset,
				Size:   int64(len(binary)),
				Digest: test.digest,
			}, path, &progress)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("Install() error = %v, want %v", err, test.wantErr)
			}

			assertInstalled(t, path, binary, test.wantErr == nil)

			if test.wantErr == nil && progress.Len() != len(binary) {
				t.Fatalf("progress got %d bytes, want %d", progress.Len(), len(binary))
			}

			assertNoTemporaryFiles(t, filepath.Dir(path))
		})
	}
}

func assertInstalled(t *testing.T, path string, want []byte, installed bool) {
	t.Helper()

	got, err := os.ReadFile(path) //nolint:gosec // The path is in a temporary directory of the test.
	if !installed {
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("got error %v reading %s, want it not to be installed", err, path)
		}

		return
	}

	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(got, want) {
		t.Fatalf("installed %q, want %q", got, want)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Perm() != 0o755 {
		t.Fatalf("installed with mode %v, want 0755", info.Mode().Perm())
	}
}

func assertNoTemporaryFiles(t *testing.T, dir string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	for _, entry := range entries {
		if entry.Name() != "up" {
			t.Fatalf("found leftover file %s", entry.Name())
		}
	}
}

func TestStable(t *testing.T) {
	t.Parallel()

	releases, err := releasesServer(t, `[
		{"tag_name": "v0.178.0", "published_at": "2026-12-01T10:00:00Z"},
		{"tag_name": "v0.180.0-rc.1"},
		{"tag_name": "v0.179.0", "body": "### Bug Fixes\n\n* **up:** fix notes\n", "assets": [{"name": "up-linux-amd64"}]}
	]`).Stable(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	tags := make([]string, 0, len(releases))
	for _, release := range releases {
		tags = append(tags, release.Tag)
	}

	if got, want := strings.Join(tags, ","), "v0.179.0,v0.178.0"; got != want {
		t.Fatalf("Stable() tags = %s, want %s", got, want)
	}

	if releases[0].Asset.Name != "" {
		t.Fatalf("Stable() asset = %q, want none", releases[0].Asset.Name)
	}

	if fixes := releases[0].Notes.Fixes; len(fixes) != 1 || fixes[0].Description != "fix notes" {
		t.Fatalf("Stable() fixes = %+v, want the parsed notes", fixes)
	}

	if got, want := releases[1].PublishedAt.Format(time.RFC3339), "2026-12-01T10:00:00Z"; got != want {
		t.Fatalf("Stable() published at = %s, want %s", got, want)
	}
}
