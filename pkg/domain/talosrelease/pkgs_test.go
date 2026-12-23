package talosrelease_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/talosrelease"
)

func TestTalosPkgs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		version string
		status  int
		body    string
		want    string
		wantErr bool
	}{
		{name: "found", version: latestTalos, body: latestPkgs + "\n", want: latestPkgs},
		{name: "unknown release", version: "v9.9.9", status: http.StatusNotFound, body: "404: Not Found", wantErr: true},
		{name: "empty", version: latestTalos, body: "\n", wantErr: true},
		{name: "not a version", version: latestTalos, body: "a b\n", wantErr: true},
		{name: "too large", version: latestTalos, body: string(make([]byte, 1024)), wantErr: true},
		{name: "invalid release", version: "main/../x", wantErr: true},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var requested string

			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
				requested = req.URL.Path

				if testCase.status != 0 {
					writer.WriteHeader(testCase.status)
				}

				_, _ = writer.Write([]byte(testCase.body))
			}))
			t.Cleanup(server.Close)

			got, err := talosrelease.NewTalosPkgs(server.Client(), server.URL+"/").PkgsVersion(t.Context(), testCase.version)
			if (err != nil) != testCase.wantErr {
				t.Fatalf("got %q, %v, want error %t", got, err, testCase.wantErr)
			}

			if err != nil && !errors.Is(err, talosrelease.ErrPkgs) {
				t.Fatalf("got %v, want %v", err, talosrelease.ErrPkgs)
			}

			if got != testCase.want {
				t.Fatalf("got %q, want %q", got, testCase.want)
			}

			if want := "/" + testCase.version + "/pkg/machinery/gendata/data/pkgs"; requested != "" && requested != want {
				t.Fatalf("got request of %s, want %s", requested, want)
			}
		})
	}
}
