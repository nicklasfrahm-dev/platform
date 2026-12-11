package selfupdate_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/selfupdate"
)

// countingServer serves the releases and counts the requests. Once failing
// is set, it responds with an error.
func countingServer(t *testing.T, requests *atomic.Int32, failing *atomic.Bool) *selfupdate.Client {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		requests.Add(1)

		if failing.Load() {
			writer.WriteHeader(http.StatusForbidden)

			return
		}

		_, _ = io.WriteString(writer, `[{"tag_name": "v0.179.0"}]`)
	}))
	t.Cleanup(server.Close)

	return selfupdate.NewClient(server.URL, "owner/repo", "test", server.Client())
}

func TestCache(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		ttl          time.Duration
		wantRequests int32
	}{
		{name: "fresh releases are cached", ttl: time.Hour, wantRequests: 1},
		{name: "failed refreshes keep stale releases", ttl: 0, wantRequests: 2},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var (
				requests atomic.Int32
				failing  atomic.Bool
			)

			cache := selfupdate.NewCache(countingServer(t, &requests, &failing), test.ttl)

			_, err := cache.Stable(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			failing.Store(true)

			releases, err := cache.Stable(t.Context())
			if err != nil {
				t.Fatalf("Stable() error = %v, want the cached releases", err)
			}

			if len(releases) != 1 || releases[0].Tag != stable {
				t.Fatalf("Stable() = %+v, want %s", releases, stable)
			}

			if got := requests.Load(); got != test.wantRequests {
				t.Fatalf("got %d requests, want %d", got, test.wantRequests)
			}
		})
	}
}

func TestCacheError(t *testing.T) {
	t.Parallel()

	var (
		requests atomic.Int32
		failing  atomic.Bool
	)

	failing.Store(true)

	_, err := selfupdate.NewCache(countingServer(t, &requests, &failing), time.Hour).Stable(t.Context())
	if err == nil {
		t.Fatal("Stable() error = nil, want the failure without cached releases")
	}
}
