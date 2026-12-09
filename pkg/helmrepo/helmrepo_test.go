package helmrepo_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/helmrepo"
)

const (
	v100 = "1.0.0"
	v120 = "1.2.0"
)

const indexYAML = `apiVersion: v1
entries:
  dex:
    - version: 0.24.1
    - version: 0.25.0-rc.1
    - version: 0.24.3
    - version: 0.9.0
  other:
    - version: 1.0.0
`

func TestLatestStable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		versions []string
		want     string
	}{
		{name: "highest", versions: []string{v120, "1.10.0", "1.9.9"}, want: "1.10.0"},
		{name: "skips pre-releases", versions: []string{"2.0.0-rc.1", v100}, want: v100},
		{name: "keeps original form", versions: []string{"v1.0.0", "v1.1.0"}, want: "v1.1.0"},
		{name: "oci build metadata", versions: []string{"1.0.0_build.1", "0.9.0"}, want: "1.0.0_build.1"},
		{name: "ignores invalid", versions: []string{"latest", "main"}, want: ""},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, _ := helmrepo.LatestStable(testCase.versions)
			if got != testCase.want {
				t.Fatalf("got %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestNewer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		candidate, current string
		want               bool
	}{
		{candidate: v120, current: "1.1.9", want: true},
		{candidate: v120, current: "v1.2.0", want: false},
		{candidate: v100, current: v120, want: false},
		{candidate: v120, current: "~1.1", want: false},
	}

	for _, testCase := range tests {
		if got := helmrepo.Newer(testCase.candidate, testCase.current); got != testCase.want {
			t.Errorf("Newer(%q, %q) = %t, want %t", testCase.candidate, testCase.current, got, testCase.want)
		}
	}
}

func TestValid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		version string
		want    bool
	}{
		{version: v120, want: true},
		{version: "v1.2.0", want: true},
		{version: "1.2.0-rc.1", want: true},
		// OCI tags replace the "+" of build metadata with "_".
		{version: "1.2.0_build.1", want: true},
		{version: "latest", want: false},
		{version: "artifacthub.io", want: false},
	}

	for _, testCase := range tests {
		if got := helmrepo.Valid(testCase.version); got != testCase.want {
			t.Errorf("Valid(%q) = %t, want %t", testCase.version, got, testCase.want)
		}
	}
}

func TestIndexDriver(t *testing.T) {
	t.Parallel()

	var requests atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		requests.Add(1)

		if req.URL.Path != "/charts/index.yaml" {
			writer.WriteHeader(http.StatusNotFound)

			return
		}

		_, _ = writer.Write([]byte(indexYAML))
	}))
	defer server.Close()

	registry := helmrepo.NewDefaultRegistry(time.Hour)

	latest, err := registry.Latest(t.Context(), server.URL+"/charts/", "dex")
	if err != nil {
		t.Fatal(err)
	}

	if latest != "0.24.3" {
		t.Fatalf("got %q, want %q", latest, "0.24.3")
	}

	// Results are cached.
	_, _ = registry.Latest(t.Context(), server.URL+"/charts/", "dex")

	if got := requests.Load(); got != 1 {
		t.Fatalf("got %d requests, want 1", got)
	}

	_, err = registry.Latest(t.Context(), server.URL+"/charts", "missing")
	if !errors.Is(err, helmrepo.ErrNotFound) {
		t.Fatalf("got error %v, want %v", err, helmrepo.ErrNotFound)
	}
}

func TestOCIDriver(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(nil)
	defer server.Close()

	host := strings.TrimPrefix(server.URL, "https://")

	server.Config.Handler = http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/token":
			if req.URL.Query().Get("scope") != "repository:org/charts/argo-cd:pull" {
				t.Errorf("unexpected scope %q", req.URL.Query().Get("scope"))
			}

			_, _ = writer.Write([]byte(`{"token":"secret"}`))
		case req.Header.Get("Authorization") != "Bearer secret":
			writer.Header().Set("WWW-Authenticate",
				`Bearer realm="`+server.URL+`/token",service="`+host+`",scope="repository:org/charts/argo-cd:pull"`)
			writer.WriteHeader(http.StatusUnauthorized)
		case req.URL.Path != "/v2/org/charts/argo-cd/tags/list":
			writer.WriteHeader(http.StatusNotFound)
		case req.URL.Query().Get("last") == "":
			writer.Header().Set("Link", `</v2/org/charts/argo-cd/tags/list?last=9.0.0&n=2>; rel="next"`)
			_, _ = writer.Write([]byte(`{"tags":["8.0.0","9.0.0"]}`))
		default:
			_, _ = writer.Write([]byte(`{"tags":["10.0.0-rc.1","9.1.0"]}`))
		}
	})

	driver := helmrepo.NewOCIDriver(server.Client())
	registry := helmrepo.NewRegistry(time.Hour)
	registry.Register("oci", driver)

	latest, err := registry.Latest(t.Context(), "oci://"+host+"/org/charts", "argo-cd")
	if err != nil {
		t.Fatal(err)
	}

	if latest != "9.1.0" {
		t.Fatalf("got %q, want %q", latest, "9.1.0")
	}

	_, err = registry.Latest(t.Context(), "oci://"+host+"/org/charts", "missing")
	if !errors.Is(err, helmrepo.ErrNotFound) {
		t.Fatalf("got error %v, want %v", err, helmrepo.ErrNotFound)
	}
}

func TestUnsupportedScheme(t *testing.T) {
	t.Parallel()

	_, err := helmrepo.NewDefaultRegistry(time.Hour).Latest(t.Context(), "file:///charts", "dex")
	if !errors.Is(err, helmrepo.ErrUnsupportedScheme) {
		t.Fatalf("got error %v, want %v", err, helmrepo.ErrUnsupportedScheme)
	}
}
