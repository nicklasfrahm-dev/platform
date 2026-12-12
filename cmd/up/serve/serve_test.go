package serve

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/version"
)

// The test signals the whole process, so it must not run in parallel.
//
//nolint:paralleltest
func TestSignalContext(t *testing.T) {
	var logs bytes.Buffer

	ctx, stop := signalContext(slog.New(slog.NewTextHandler(&logs, nil)))
	defer stop()

	err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM)
	if err != nil {
		t.Fatal(err)
	}

	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("context was not cancelled by the signal")
	}

	if got := logs.String(); !strings.Contains(got, "signal=terminated") {
		t.Fatalf("got logs %q, want the signal to be logged", got)
	}
}

func TestServeDrainsRequests(t *testing.T) {
	t.Parallel()

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	addr := listener.Addr().String()

	err = listener.Close()
	if err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	cancelled := make(chan bool, 1)
	shuttingDown := make(chan struct{})

	server := newServer(addr, http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		close(started)
		<-release

		cancelled <- req.Context().Err() != nil

		_, _ = io.WriteString(writer, "done")
	}), func() { close(shuttingDown) })

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	served := make(chan error, 1)

	go func() { served <- serve(ctx, slog.New(slog.DiscardHandler), server) }()

	responses := make(chan string, 1)

	go func() { responses <- request(t, "http://"+addr) }()

	<-started
	cancel()
	<-shuttingDown
	close(release)

	if <-cancelled {
		t.Fatal("request context was cancelled on shutdown, want it to be drained")
	}

	if got := <-responses; got != "done" {
		t.Fatalf("got response %q, want %q", got, "done")
	}

	err = <-served
	if err != nil {
		t.Fatalf("got error %v, want a clean shutdown", err)
	}
}

// request retries until the server accepts connections and returns the body.
func request(t *testing.T, url string) string {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for {
		resp, err := http.Get(url) //nolint:gosec,noctx // The URL is local and the test bounds the time.
		if err != nil {
			if time.Now().After(deadline) {
				t.Errorf("failed to request %s: %v", url, err)

				return ""
			}

			time.Sleep(10 * time.Millisecond)

			continue
		}

		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if err != nil {
			t.Errorf("failed to read response: %v", err)
		}

		return string(body)
	}
}

func TestWorkflowAppVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		version string
		want    string
	}{
		{version: "v0.176.1", want: "0"},
		{version: "v1.2.3", want: "1"},
		{version: "v12.0.0-rc.1", want: "12"},
		{version: "v0.176.2-0.20261210120000-0123456789ab+dirty", want: "0"},
		// Test binaries have no version, so they report dev.
		{version: version.String(), want: "0"},
		{version: "1.2.3", want: "1"},
		{version: "2.0.0-rc.1+build", want: "2"},
		{version: "vv1.2.3", want: "0"},
		{version: "", want: "0"},
	}

	for _, test := range tests {
		if got := workflowAppVersion(test.version); got != test.want {
			t.Errorf("got %q for %q, want %q", got, test.version, test.want)
		}
	}
}
