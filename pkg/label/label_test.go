package label_test

import (
	"errors"
	"image"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/label"
)

const machineURL = "https://up.nicklasfrahm.dev/app/machines/nanopir5s-0001"

type renderTest struct {
	name      string
	label     label.Label
	wantErr   error
	wantBlack []image.Rectangle
	wantWhite []image.Rectangle
}

func renderTests() []renderTest {
	lines := []string{"nanopir5s-0001", "32:de:fa:97:71:4f", "admin@example.com", "+45 00 00 00 00"}
	// The QR code starts at the left margin, the text at the right of it.
	qrArea := image.Rect(0, 0, 100, label.Height)
	textArea := image.Rect(100, 0, label.Width, label.Height)

	return []renderTest{
		{
			name:      "QR code and lines",
			label:     label.Label{URL: machineURL, Lines: lines},
			wantBlack: []image.Rectangle{qrArea, textArea},
		},
		{
			name:      "QR code only",
			label:     label.Label{URL: machineURL},
			wantBlack: []image.Rectangle{qrArea},
			wantWhite: []image.Rectangle{textArea},
		},
		{
			name:      "lines only",
			label:     label.Label{Lines: lines},
			wantBlack: []image.Rectangle{image.Rect(0, 0, 30, label.Height)},
		},
		{
			name:    "empty",
			label:   label.Label{},
			wantErr: label.ErrEmpty,
		},
		{
			name:    "too many lines",
			label:   label.Label{URL: machineURL, Lines: strings.Split(strings.Repeat("line,", 12), ",")},
			wantErr: label.ErrTooLong,
		},
		{
			name:    "line too long",
			label:   label.Label{URL: machineURL, Lines: []string{strings.Repeat("x", 80)}},
			wantErr: label.ErrTooLong,
		},
		{
			name:    "URL too long",
			label:   label.Label{URL: machineURL + "/" + strings.Repeat("x", 400)},
			wantErr: label.ErrTooLong,
		},
	}
}

func TestRender(t *testing.T) {
	t.Parallel()

	for _, test := range renderTests() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			img, err := label.Render(test.label)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("got error %v, want %v", err, test.wantErr)
			}

			if test.wantErr != nil {
				return
			}

			if got := img.Bounds(); got != image.Rect(0, 0, label.Width, label.Height) {
				t.Fatalf("got bounds %v, want %dx%d", got, label.Width, label.Height)
			}

			for _, area := range test.wantBlack {
				if black(img, area) == 0 {
					t.Errorf("got no black pixels in %v", area)
				}
			}

			for _, area := range test.wantWhite {
				if count := black(img, area); count != 0 {
					t.Errorf("got %d black pixels in %v, want none", count, area)
				}
			}
		})
	}
}

// black counts the black pixels in area.
func black(img *image.Paletted, area image.Rectangle) int {
	count := 0

	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			if img.ColorIndexAt(x, y) == 1 {
				count++
			}
		}
	}

	return count
}

// TestRenderQRSize checks that longer URLs, which need more modules, do not
// shrink the QR code.
func TestRenderQRSize(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		url  string
	}{
		{name: "29 modules", url: "https://up.nicklasfrahm.dev/app/machines/raspi4b-0001"},
		{name: "33 modules", url: "https://up.nicklasfrahm.dev/app/machines/odroidc4-0001"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			img, err := label.Render(label.Label{URL: test.url})
			if err != nil {
				t.Fatal(err)
			}

			if got := extent(img); got.Dx() != wantQRSize || got.Dy() != wantQRSize {
				t.Fatalf("got QR code of %v, want %dx%d", got.Size(), wantQRSize, wantQRSize)
			}
		})
	}
}

// wantQRSize is the side of every QR code, 11 mm at 203 dpi.
const wantQRSize = 88

// extent returns the bounds of the black pixels.
func extent(img *image.Paletted) image.Rectangle {
	var bounds image.Rectangle

	for y := range label.Height {
		for x := range label.Width {
			if img.ColorIndexAt(x, y) == 1 {
				bounds = bounds.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}

	return bounds
}
