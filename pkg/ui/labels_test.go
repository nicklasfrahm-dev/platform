package ui_test

import (
	"image/png"
	"net/http"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/label"
)

func TestMachineLabel(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	tests := []struct {
		name       string
		path       string
		wantStatus int
	}{
		{name: "defined machine", path: "/app/machines/alpaca/label.png", wantStatus: http.StatusOK},
		{name: "unknown machine", path: "/app/machines/nope/label.png", wantStatus: http.StatusNotFound},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+test.path, nil)
			if err != nil {
				t.Fatal(err)
			}

			res, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = res.Body.Close() }()

			if res.StatusCode != test.wantStatus {
				t.Fatalf("got status %d, want %d", res.StatusCode, test.wantStatus)
			}

			if test.wantStatus != http.StatusOK {
				return
			}

			if got := res.Header.Get("Content-Type"); got != "image/png" {
				t.Fatalf("got content type %q, want image/png", got)
			}

			img, err := png.Decode(res.Body)
			if err != nil {
				t.Fatal(err)
			}

			if got := img.Bounds().Size(); got.X != label.Width || got.Y != label.Height {
				t.Fatalf("got size %v, want %dx%d", got, label.Width, label.Height)
			}
		})
	}
}
