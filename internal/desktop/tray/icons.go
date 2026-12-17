package tray

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io/fs"

	"github.com/team-mintc/ccdaddy/internal/desktop/ico"
)

// The icon files a backend reads, per the assets/desktop/tray contract. Each
// is a function of the state's Name, so the contract is spelled once.
func icoPath(s State) string           { return "tray/" + s.Name() + ".ico" }
func pngPath(s State, size int) string { return fmt.Sprintf("tray/%s-%d.png", s.Name(), size) }

// linuxIconSizes are the pixel sizes the contract ships for Linux.
var linuxIconSizes = []int{22, 44}

// Pixmap is one icon image in the StatusNotifierItem wire format, field for
// field (signature (iiay)): width, height, and ARGB32 pixels, one 32-bit
// big-endian word per pixel, rows top to bottom.
type Pixmap struct {
	Width, Height int32
	Pixels        []byte
}

// decodePixmap turns a PNG into a Pixmap.
func decodePixmap(b []byte) (Pixmap, error) {
	src, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return Pixmap{}, err
	}
	r := src.Bounds()
	// Non-premultiplied: the wire format's alpha is straight, as PNG's is.
	nrgba := image.NewNRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Draw(nrgba, nrgba.Bounds(), src, r.Min, draw.Src)
	px := make([]byte, 0, 4*r.Dx()*r.Dy())
	for i := 0; i < len(nrgba.Pix); i += 4 {
		p := nrgba.Pix[i : i+4]
		px = append(px, p[3], p[0], p[1], p[2])
	}
	return Pixmap{Width: int32(r.Dx()), Height: int32(r.Dy()), Pixels: px}, nil
}

// loadPixmaps reads every state's Linux PNGs into pixmaps, so a missing or
// broken asset fails the tray at start, not at the first state change.
func loadPixmaps(icons fs.FS) (map[State][]Pixmap, error) {
	out := map[State][]Pixmap{}
	for _, s := range States() {
		for _, size := range linuxIconSizes {
			b, err := fs.ReadFile(icons, pngPath(s, size))
			if err != nil {
				return nil, err
			}
			pm, err := decodePixmap(b)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", pngPath(s, size), err)
			}
			out[s] = append(out[s], pm)
		}
	}
	return out, nil
}

// loadICOs reads every state's Windows icon and splits it, for the same
// reason loadPixmaps reads them all up front.
func loadICOs(icons fs.FS) (map[State][]ico.Image, error) {
	out := map[State][]ico.Image{}
	for _, s := range States() {
		b, err := fs.ReadFile(icons, icoPath(s))
		if err != nil {
			return nil, err
		}
		imgs, err := ico.Parse(b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", icoPath(s), err)
		}
		out[s] = imgs
	}
	return out, nil
}
