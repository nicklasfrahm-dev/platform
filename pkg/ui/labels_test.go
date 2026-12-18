package ui_test

import (
	"image"
	"image/png"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/label"
)

const alpacaLabel = "/app/machines/alpaca/label.png"

func TestMachineLabel(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	tests := []struct {
		name       string
		method     string
		path       string
		lines      []string
		wantStatus int
	}{
		{name: "defined machine", method: http.MethodGet, path: alpacaLabel, wantStatus: http.StatusOK},
		{
			name:       "contact lines",
			method:     http.MethodPost,
			path:       alpacaLabel,
			lines:      []string{"admin@example.com", " ", "+45 00 00 00 00"},
			wantStatus: http.StatusOK,
		},
		{
			name:       "too many lines",
			method:     http.MethodPost,
			path:       alpacaLabel,
			lines:      strings.Split(strings.Repeat("line,", 12), ","),
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "unknown machine",
			method:     http.MethodGet,
			path:       "/app/machines/nope/label.png",
			wantStatus: http.StatusNotFound,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			res := requestLabel(t, server.Client(), test.method, server.URL+test.path, test.lines)
			defer func() { _ = res.Body.Close() }()

			if res.StatusCode != test.wantStatus {
				t.Fatalf("got status %d, want %d", res.StatusCode, test.wantStatus)
			}

			if test.wantStatus == http.StatusOK {
				checkLabel(t, res)
			}
		})
	}
}

// checkLabel checks that the response is a PNG of the size of a label.
func checkLabel(t *testing.T, res *http.Response) {
	t.Helper()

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
}

// TestMachineLabelContact checks that the posted contact lines are printed,
// which adds black pixels to the label.
func TestMachineLabelContact(t *testing.T) {
	t.Parallel()

	server, _ := newTestServer(t)

	without := labelImage(t, server.Client(), http.MethodGet, server.URL+alpacaLabel, nil)
	with := labelImage(t, server.Client(), http.MethodPost, server.URL+alpacaLabel, []string{"admin@example.com"})

	if black(with) <= black(without) {
		t.Fatalf("got %d black pixels with contact, want more than %d without", black(with), black(without))
	}
}

func requestLabel(t *testing.T, client *http.Client, method, target string, lines []string) *http.Response {
	t.Helper()

	form := url.Values{"line": lines}

	req, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	return res
}

func labelImage(t *testing.T, client *http.Client, method, target string, lines []string) image.Image {
	t.Helper()

	res := requestLabel(t, client, method, target, lines)
	defer func() { _ = res.Body.Close() }()

	img, err := png.Decode(res.Body)
	if err != nil {
		t.Fatal(err)
	}

	return img
}

func black(img image.Image) int {
	count := 0

	bounds := img.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if gray, _, _, _ := img.At(x, y).RGBA(); gray == 0 {
				count++
			}
		}
	}

	return count
}
