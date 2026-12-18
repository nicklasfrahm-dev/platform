// Package label renders asset labels for NIIMBOT label printers: a QR code
// followed by lines of text, in black and white.
package label

import (
	_ "embed"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"sync"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"rsc.io/qr"
)

const (
	// Width is the length of a 40x12 mm label in pixels at the 203 dpi of a
	// NIIMBOT D11.
	Width = 320
	// Height is the width of a 40x12 mm label in pixels, which is the 96 dot
	// printhead of a NIIMBOT D11.
	Height = 96

	// marginX keeps the content off the rounded ends of the label.
	marginX = 2
	// marginY keeps the content off the edges of the printhead.
	marginY = 1
	// qrInset moves the QR code further off the start of the label.
	qrInset = 2
	// gap separates the QR code from the text.
	gap = 4
	// qrSize is the side of the QR code in pixels, 11 mm, whatever the number
	// of its modules, so that longer URLs do not shrink it.
	qrSize = 88
	// minModule is the smallest module of the QR code in pixels, as modules
	// of a single dot are too small to scan.
	minModule = 2

	// dpi is the resolution of the printhead of a NIIMBOT D11.
	dpi = 203
	// fontSize is the size of the text in points, which shrinks in steps of
	// fontStep down to minFontSize if a line does not fit.
	fontSize    = 6.5
	minFontSize = 4
	fontStep    = 0.25
	// threshold is the gray level below which anti-aliased text is black.
	threshold = 128
)

var (
	// ErrEmpty is returned for a label without a URL and without lines.
	ErrEmpty = errors.New("label has neither a URL nor lines")
	// ErrTooLong is returned if the URL or the lines do not fit on the label.
	ErrTooLong = errors.New("content does not fit on the label")
)

// Label is the content of a label.
type Label struct {
	// URL is encoded as a QR code at the start of the label. The QR code is
	// omitted if the URL is empty.
	URL string
	// Lines are printed next to the QR code, in the largest font size that
	// fits all of them.
	Lines []string
}

// latoBold is Lato Bold under the SIL Open Font License in LICENSE.lato. It is
// embedded unmodified, as the license reserves its name for the original.
//
//go:embed Lato-Bold.ttf
var latoBold []byte

var bold = sync.OnceValues(func() (*opentype.Font, error) { //nolint:gochecknoglobals // Parsed once.
	return opentype.Parse(latoBold)
})

// Render draws the label in black and white, Width by Height pixels.
func Render(label Label) (*image.Paletted, error) {
	if label.URL == "" && len(label.Lines) == 0 {
		return nil, ErrEmpty
	}

	img := image.NewPaletted(image.Rect(0, 0, Width, Height), color.Palette{color.White, color.Black})
	left := marginX

	if label.URL != "" {
		size, err := drawQR(img, label.URL, left+qrInset)
		if err != nil {
			return nil, err
		}

		left += qrInset + size + gap
	}

	if len(label.Lines) > 0 {
		err := drawLines(img, image.Rect(left, marginY, Width-marginX, Height-marginY), label.Lines)
		if err != nil {
			return nil, err
		}
	}

	return img, nil
}

// drawQR draws the URL as a QR code of qrSize at the left edge and returns
// its width. Its modules are spread evenly over qrSize, so that they differ
// by at most one pixel.
func drawQR(img *image.Paletted, url string, left int) (int, error) {
	code, err := qr.Encode(url, qr.L)
	if err != nil {
		return 0, fmt.Errorf("failed to encode QR code: %w", err)
	}

	if qrSize < minModule*code.Size {
		return 0, fmt.Errorf("%w: QR code of %d modules", ErrTooLong, code.Size)
	}

	// edge returns the offset of the module at index.
	edge := func(index int) int {
		return index * qrSize / code.Size
	}
	top := center(Height, qrSize)

	for row := range code.Size {
		for col := range code.Size {
			if !code.Black(col, row) {
				continue
			}

			module := image.Rect(left+edge(col), top+edge(row), left+edge(col+1), top+edge(row+1))
			draw.Draw(img, module, image.NewUniform(color.Black), image.Point{}, draw.Src)
		}
	}

	return qrSize, nil
}

// drawLines draws the lines vertically centered in area, in the largest font
// size that fits all of them.
func drawLines(img *image.Paletted, area image.Rectangle, lines []string) error {
	textFont, err := bold()
	if err != nil {
		return fmt.Errorf("failed to parse font: %w", err)
	}

	for size := fontSize; size >= minFontSize; size -= fontStep {
		face, err := opentype.NewFace(textFont, &opentype.FaceOptions{
			Size:    size,
			DPI:     dpi,
			Hinting: font.HintingFull,
		})
		if err != nil {
			return fmt.Errorf("failed to create font face: %w", err)
		}

		drawn := drawFace(img, area, lines, face)

		_ = face.Close()

		if drawn {
			return nil
		}
	}

	return fmt.Errorf("%w: %d lines", ErrTooLong, len(lines))
}

// drawFace draws the lines in face if they fit into area and reports whether
// they did.
func drawFace(img *image.Paletted, area image.Rectangle, lines []string, face font.Face) bool {
	metrics := face.Metrics()
	lineHeight := metrics.Height.Ceil()

	if len(lines)*lineHeight > area.Dy() {
		return false
	}

	for _, line := range lines {
		if font.MeasureString(face, line).Ceil() > area.Dx() {
			return false
		}
	}

	// The text is anti-aliased on gray and then thresholded, as the printer
	// only prints black and white.
	gray := image.NewGray(area)
	draw.Draw(gray, area, image.White, image.Point{}, draw.Src)

	top := area.Min.Y + center(area.Dy(), len(lines)*lineHeight)
	drawer := font.Drawer{Dst: gray, Src: image.Black, Face: face}

	for i, line := range lines {
		drawer.Dot = fixed.P(area.Min.X, top+i*lineHeight+metrics.Ascent.Ceil())
		drawer.DrawString(line)
	}

	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			if gray.GrayAt(x, y).Y < threshold {
				img.SetColorIndex(x, y, 1)
			}
		}
	}

	return true
}

// center returns the offset that centers size in space.
func center(space, size int) int {
	return (space - size) / 2 //nolint:mnd // Half of the remaining space.
}
