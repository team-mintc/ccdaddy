package tray

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io/fs"
)

// The icon files a backend reads, per the assets/desktop/tray contract. Each
// is a function of the state's Name, so the contract is spelled once.
func icoPath(s State) string           { return "tray/" + s.Name() + ".ico" }
func pngPath(s State, size int) string { return fmt.Sprintf("tray/%s-%d.png", s.Name(), size) }

// linuxIconSizes are the pixel sizes the contract ships for Linux.
var linuxIconSizes = []int{22, 44}

// icoImage is one image inside an .ico file.
type icoImage struct {
	width, height int
	data          []byte
}

// parseICO splits an .ico file into its images. Each image's bytes are a PNG
// or a headerless BMP, exactly what CreateIconFromResourceEx takes.
func parseICO(b []byte) ([]icoImage, error) {
	const dirLen, entryLen = 6, 16
	if len(b) < dirLen || binary.LittleEndian.Uint16(b[0:]) != 0 || binary.LittleEndian.Uint16(b[2:]) != 1 {
		return nil, errors.New("not an .ico file")
	}
	n := int(binary.LittleEndian.Uint16(b[4:]))
	if n == 0 || len(b) < dirLen+n*entryLen {
		return nil, errors.New("an .ico directory that is empty or truncated")
	}
	out := make([]icoImage, 0, n)
	for i := 0; i < n; i++ {
		e := b[dirLen+i*entryLen:]
		w, h := int(e[0]), int(e[1])
		// 0 means 256.
		if w == 0 {
			w = 256
		}
		if h == 0 {
			h = 256
		}
		size := int(binary.LittleEndian.Uint32(e[8:]))
		off := int(binary.LittleEndian.Uint32(e[12:]))
		if off < 0 || size <= 0 || off > len(b) || size > len(b)-off {
			return nil, fmt.Errorf(".ico image %d lies outside the file", i)
		}
		out = append(out, icoImage{width: w, height: h, data: b[off : off+size]})
	}
	return out, nil
}

// pickICO is the image to draw at want pixels: the smallest one at least that
// large, else the largest. Scaling down is what Windows does well; scaling up
// is a blur.
func pickICO(imgs []icoImage, want int) icoImage {
	best := -1
	for i, im := range imgs {
		if im.width < want {
			continue
		}
		if best < 0 || im.width < imgs[best].width {
			best = i
		}
	}
	if best >= 0 {
		return imgs[best]
	}
	for i, im := range imgs {
		if best < 0 || im.width > imgs[best].width {
			best = i
		}
	}
	return imgs[best]
}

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
func loadICOs(icons fs.FS) (map[State][]icoImage, error) {
	out := map[State][]icoImage{}
	for _, s := range States() {
		b, err := fs.ReadFile(icons, icoPath(s))
		if err != nil {
			return nil, err
		}
		imgs, err := parseICO(b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", icoPath(s), err)
		}
		out[s] = imgs
	}
	return out, nil
}
