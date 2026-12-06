package endoflife_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/endoflife"
)

const kubernetes = `[
  {"cycle": "1.37", "support": "2027-08-28", "eol": "2027-10-28", "latest": "1.37.3"},
  {"cycle": "1.0", "support": true, "eol": true, "latest": "1.0.7"}
]`

func newServer(t *testing.T, requests *atomic.Int32, fail *atomic.Bool) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		requests.Add(1)

		if fail.Load() {
			writer.WriteHeader(http.StatusInternalServerError)

			return
		}

		if req.URL.Path != "/api/kubernetes.json" {
			t.Errorf("unexpected path %s", req.URL.Path)
		}

		_, _ = writer.Write([]byte(kubernetes))
	}))
	t.Cleanup(server.Close)

	return server
}

func TestClientCycles(t *testing.T) {
	t.Parallel()

	var (
		requests atomic.Int32
		fail     atomic.Bool
	)

	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	cycles, err := endoflife.NewClient(newServer(t, &requests, &fail).URL+"/", time.Hour).Cycles(t.Context(), "kubernetes")
	if err != nil {
		t.Fatal(err)
	}

	if len(cycles) != 2 || cycles[0].Cycle != "1.37" || cycles[0].Latest != "1.37.3" {
		t.Fatalf("unexpected cycles: %+v", cycles)
	}

	if cycles[0].Support.Passed(now) || cycles[0].EOL.Passed(now) {
		t.Fatal("1.37 should still be supported")
	}

	if !cycles[1].Support.Passed(now) || !cycles[1].EOL.Passed(now) {
		t.Fatal("1.0 should have reached its end of life")
	}
}

func TestClientCaching(t *testing.T) {
	t.Parallel()

	var (
		requests atomic.Int32
		fail     atomic.Bool
	)

	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	client := endoflife.NewClient(newServer(t, &requests, &fail).URL, time.Hour)
	endoflife.SetClock(client, func() time.Time { return now })

	_, _ = client.Cycles(t.Context(), "kubernetes")
	_, _ = client.Cycles(t.Context(), "kubernetes")

	if got := requests.Load(); got != 1 {
		t.Fatalf("got %d requests, want 1 because cached responses do not hit the API", got)
	}

	// A failed refresh keeps serving the previous cycles.
	fail.Store(true)

	now = now.Add(2 * time.Hour)

	cycles, err := client.Cycles(t.Context(), "kubernetes")
	if err != nil || len(cycles) != 2 {
		t.Fatalf("got %d cycles and error %v, want stale cycles", len(cycles), err)
	}
}

func TestClientError(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	_, err := endoflife.NewClient(server.URL, time.Hour).Cycles(t.Context(), "nope")
	if err == nil {
		t.Fatal("expected an error")
	}
}
