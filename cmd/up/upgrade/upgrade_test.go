package upgrade

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/pkg/selfupdate"
)

// binary is the content of the released binary served by releaseServer.
const binary = "#!/bin/sh\necho up\n"

// releaseNotes is the URL of the release pages served by releaseServer.
const releaseNotes = "https://github.com/owner/repo/releases/tag/"

const (
	// installed is the version of the running binary in the tests.
	installed = "v0.179.0"
	// latest is the latest stable release in the tests.
	latest = "v0.180.0"
	// devBuild is the version of a binary built without version information.
	devBuild = "dev"
)

// latestNotes are the release notes of the release served by releaseServer.
const latestNotes = "### Features\n\n" +
	"* **up:** add release notes ([#2](https://github.com/owner/repo/issues/2)) " +
	"([abcdef0](https://github.com/owner/repo/commit/abcdef0))\n\n" +
	"### Bug Fixes\n\n" +
	"* **deps:** bump go ([#1](https://github.com/owner/repo/issues/1))\n"

// wantChanges are latestNotes as shown by printNotes without colors.
const wantChanges = "\nFeatures\n  • add release notes (#2)\n\nBug fixes\n  • deps: bump go (#1)\n"

// oldFix is a bug fix of an old release served by releaseServer, which is
// not newer than any version in the tests.
const oldFix = "fix an old bug"

// releaseServer serves the release tag with the binary of this platform,
// next to an old release.
func releaseServer(t *testing.T, tag string) *selfupdate.Client {
	t.Helper()

	mux := http.NewServeMux()

	var server *httptest.Server

	mux.HandleFunc("GET /repos/owner/repo/releases", func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(writer, `[{"tag_name": %q, "html_url": %q, "body": %q, `+
			`"assets": [{"name": %q, "browser_download_url": %q, "size": %d}]}, `+
			`{"tag_name": "v0.1.0", "body": %q, "assets": [{"name": %q}]}]`,
			tag, releaseNotes+tag, latestNotes, assetName(), server.URL+"/download/"+assetName(), len(binary),
			"### Bug Fixes\n\n* **up:** "+oldFix+"\n", assetName())
	})
	mux.HandleFunc("GET /download/", func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(writer, binary)
	})

	server = httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return selfupdate.NewClient(server.URL, "owner/repo", "test", server.Client())
}

// releaseServerOf returns a function that creates a releaseServer of tag.
func releaseServerOf(tag string) func(t *testing.T) *selfupdate.Client {
	return func(t *testing.T) *selfupdate.Client {
		t.Helper()

		return releaseServer(t, tag)
	}
}

// unavailableUpdater returns a client whose releases cannot be listed.
func unavailableUpdater(t *testing.T) *selfupdate.Client {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)

	return selfupdate.NewClient(server.URL, "owner/repo", "test", server.Client())
}

// slowUpdater returns a client whose releases are listed after the request
// has been cancelled.
func slowUpdater(t *testing.T) *selfupdate.Client {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		<-req.Context().Done()
	}))
	t.Cleanup(server.Close)

	return selfupdate.NewClient(server.URL, "owner/repo", "test", server.Client())
}

func TestCheckVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		updater  func(t *testing.T) *selfupdate.Client
		current  string
		wantHint string
	}{
		{
			name:    "newer release",
			updater: releaseServerOf(latest),
			current: installed,
			wantHint: "\nA new release of up is available: " + installed + " → " + latest + "\n" +
				"Run `up upgrade` to install it.\n",
		},
		{
			name:    "latest release",
			updater: releaseServerOf(installed),
			current: installed,
		},
		{
			name:    "development build",
			updater: releaseServerOf(latest),
			current: devBuild,
		},
		{
			name:    "unavailable releases",
			updater: unavailableUpdater,
			current: installed,
		},
		{
			name:    "slow releases",
			updater: slowUpdater,
			current: installed,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			start := time.Now()

			StartVersionCheck(t.Context(), &cobra.Command{}, nil, test.updater(t), test.current).Report(&out)

			if elapsed := time.Since(start); elapsed > 2*versionCheckTimeout {
				t.Fatalf("check took %v, want at most %v", elapsed, versionCheckTimeout)
			}

			if got := out.String(); got != test.wantHint {
				t.Fatalf("got hint %q, want %q", got, test.wantHint)
			}
		})
	}
}

func TestUpgrade(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		current       string
		wantOut       string
		wantNotes     bool
		wantInstalled bool
	}{
		{
			name:          "newer release",
			current:       installed,
			wantOut:       "Upgrading up " + installed + " → " + latest + "\nInstalled up " + latest + " to ",
			wantNotes:     true,
			wantInstalled: true,
		},
		{
			name:          "development build",
			current:       devBuild,
			wantOut:       "Upgrading up " + devBuild + " → " + latest + "\nInstalled up " + latest + " to ",
			wantNotes:     true,
			wantInstalled: true,
		},
		{
			name:    "latest release",
			current: latest,
			wantOut: "up " + latest + " is already the latest release.\n",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			path := filepath.Join(t.TempDir(), ".local", "bin", "up")

			err := upgrade(t.Context(), &out, releaseServer(t, latest), test.current, path)
			if err != nil {
				t.Fatal(err)
			}

			got := out.String()
			if !strings.HasPrefix(got, test.wantOut) {
				t.Fatalf("got output %q, want it to start with %q", got, test.wantOut)
			}

			notes := wantChanges + "\nRelease notes: " + releaseNotes + latest + "\n"
			if strings.HasSuffix(got, notes) != test.wantNotes {
				t.Fatalf("got output %q, want release notes %t", got, test.wantNotes)
			}

			if strings.Contains(got, oldFix) {
				t.Fatalf("got output %q, want no changes of releases older than %s", got, test.current)
			}

			assertInstalled(t, path, test.wantInstalled)
		})
	}
}

// assertInstalled asserts whether the binary is installed at path.
func assertInstalled(t *testing.T, path string, want bool) {
	t.Helper()

	got, err := os.ReadFile(path) //nolint:gosec // The path is in a temporary directory of the test.
	if !want {
		if !os.IsNotExist(err) {
			t.Fatalf("got error %v reading %s, want it not to be installed", err, path)
		}

		return
	}

	if err != nil {
		t.Fatal(err)
	}

	if string(got) != binary {
		t.Fatalf("installed %q, want %q", got, binary)
	}
}

func TestPreview(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		current string
		want    string
	}{
		{
			name:    "upgrade available",
			current: installed,
			want: "A new release of up is available: " + installed + " → " + latest + "\n" + wantChanges +
				"\nRelease notes: " + releaseNotes + latest + "\n\nRun `up upgrade` to install it.\n",
		},
		{
			name:    "up to date",
			current: latest,
			want:    "up " + latest + " is already the latest release.\n",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			err := preview(t.Context(), &out, releaseServer(t, latest), test.current)
			if err != nil {
				t.Fatal(err)
			}

			if got := out.String(); got != test.want {
				t.Fatalf("got output %q, want %q", got, test.want)
			}
		})
	}
}

func TestUpgradeUnavailable(t *testing.T) {
	t.Parallel()

	err := upgrade(t.Context(), io.Discard, unavailableUpdater(t), installed, filepath.Join(t.TempDir(), "up"))
	if err == nil || !strings.Contains(err.Error(), "failed to find the latest release") {
		t.Fatalf("got error %v, want the latest release not to be found", err)
	}
}

func TestHomePath(t *testing.T) {
	t.Parallel()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}

	tests := []struct {
		path string
		want string
	}{
		{path: filepath.Join(home, ".local", "bin", "up"), want: filepath.Join("~", ".local", "bin", "up")},
		{path: home + "-other/up", want: home + "-other/up"},
		{path: "/usr/local/bin/up", want: "/usr/local/bin/up"},
	}

	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			t.Parallel()

			if got := homePath(test.path); got != test.want {
				t.Fatalf("homePath(%q) = %q, want %q", test.path, got, test.want)
			}
		})
	}
}
