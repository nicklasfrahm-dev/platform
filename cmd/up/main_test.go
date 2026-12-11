package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/clienttest"
	"github.com/nicklasfrahm-dev/platform/pkg/selfupdate"
	"github.com/nicklasfrahm-dev/platform/pkg/version"
)

const (
	helpFlag = "--help"
	bogus    = "bogus"
	serveCmd = "serve"
)

func TestBanner(t *testing.T) {
	t.Parallel()

	out, err := run(t, "")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(out, "██╗   ██╗██████╗") || !strings.Contains(out, "╚═╝      "+version.String()) {
		t.Fatalf("got %q, want the logo with the version", out)
	}

	if strings.Contains(out, "\x1b[") {
		t.Fatalf("got %q, want no colors without a terminal", out)
	}

	sub, err := run(t, "", "config", helpFlag)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(sub, "██") {
		t.Fatalf("got %q, want no logo in the help of subcommands", sub)
	}

	if colored := banner(true); !strings.Contains(colored, "\x1b[38;5;218m") {
		t.Fatalf("got %q, want colors", colored)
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
		{name: "help of serve", args: []string{serveCmd, helpFlag}, wantOut: "UP_* environment variables"},
		{name: "unknown command", args: []string{bogus}, wantErr: `unknown command "bogus"`},
		{name: "arguments to serve", args: []string{serveCmd, bogus}, wantErr: `unknown command "bogus"`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			root := newRootCommand()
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

func TestExecuteChecksVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		args       []string
		wantChecks int64
		wantErr    bool
	}{
		{name: "client", args: nil, wantChecks: 1},
		{name: "help", args: []string{helpFlag}, wantChecks: 1},
		{name: "help of a subcommand", args: []string{"config", helpFlag}, wantChecks: 1},
		{name: "subcommand", args: []string{"version"}, wantChecks: 1},
		{name: "unknown command", args: []string{bogus}, wantChecks: 1, wantErr: true},
		{name: "unknown flag", args: []string{"version", "--" + bogus}, wantChecks: 1, wantErr: true},
		{name: "serve", args: []string{serveCmd, helpFlag}, wantChecks: 0},
		{name: "upgrade", args: []string{"upgrade", helpFlag}, wantChecks: 0},
		{name: "shell completion", args: []string{"__complete", ""}, wantChecks: 0},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var checks atomic.Int64

			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				checks.Add(1)
				writer.WriteHeader(http.StatusServiceUnavailable)
			}))
			t.Cleanup(server.Close)

			root := newRootCommand()
			root.SetOut(io.Discard)
			root.SetErr(io.Discard)

			code := execute(root, selfupdate.NewClient(server.URL, "owner/repo", "test", server.Client()), test.args)
			if (code != 0) != test.wantErr {
				t.Fatalf("got exit code %d, want error %t", code, test.wantErr)
			}

			if got := checks.Load(); got != test.wantChecks {
				t.Fatalf("checked %d times, want %d", got, test.wantChecks)
			}
		})
	}
}

// run executes up with args and stdin and returns its output.
func run(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()

	return clienttest.Run(t, newRootCommand(), stdin, args...)
}
