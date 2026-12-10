package main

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

func TestRootCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		args    []string
		wantOut string
		wantErr string
	}{
		{name: "client mode by default", args: nil, wantOut: "Serve the API and the web interface"},
		{name: "help of serve", args: []string{"serve", "--help"}, wantOut: "UP_* environment variables"},
		{name: "unknown command", args: []string{"bogus"}, wantErr: `unknown command "bogus"`},
		{name: "arguments to serve", args: []string{"serve", "bogus"}, wantErr: `unknown command "bogus"`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			root := newRootCommand(unavailableUpdater(t))
			root.SetOut(&out)
			root.SetErr(&out)
			root.SetArgs(test.args)

			err := root.Execute()

			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("got error %v, want %q", err, test.wantErr)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if !strings.Contains(out.String(), test.wantOut) {
				t.Fatalf("got output %q, want it to contain %q", out.String(), test.wantOut)
			}
		})
	}
}
