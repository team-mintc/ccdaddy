// Package ico reads Windows .ico files and chooses the image to draw at a
// given size. The tray and the app window both draw from .ico files, at sizes
// that follow the monitor's scale, and this is the one place that decides
// which image fits.
//
// This file is pure and builds everywhere; ico_windows.go turns an image into
// an icon handle at the size the system asks for.
package ico

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Image is one image inside an .ico file.
type Image struct {
	Width, Height int
	// Data is the image resource itself: a PNG stream or a BMP without its
	// file header, which is what CreateIconFromResourceEx takes.
	Data []byte
}

// Parse splits an .ico file into its images. A malformed file is an error,
// never a panic, and a file that parses holds at least one image.
func Parse(b []byte) ([]Image, error) {
	const header, entry = 6, 16
	if len(b) < header || binary.LittleEndian.Uint16(b[0:]) != 0 || binary.LittleEndian.Uint16(b[2:]) != 1 {
		return nil, errors.New("not an .ico file")
	}
	n := int(binary.LittleEndian.Uint16(b[4:]))
	if n == 0 || len(b) < header+n*entry {
		return nil, errors.New("the .ico directory is empty or truncated")
	}
	out := make([]Image, 0, n)
	for i := 0; i < n; i++ {
		e := b[header+i*entry:]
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
		if size <= 0 || off < 0 || off > len(b) || size > len(b)-off {
			return nil, fmt.Errorf("the .ico image %d lies outside the file", i)
		}
		out = append(out, Image{Width: w, Height: h, Data: b[off : off+size]})
	}
	return out, nil
}

// Pick is the image to draw in a square of size pixels: the smallest one at
// least that large (an exact fit when there is one), else the largest.
// Scaling down is what Windows does well; scaling up is a blur. imgs must not
// be empty, which Parse guarantees.
func Pick(imgs []Image, size int) Image {
	best := -1
	for i, im := range imgs {
		if im.Width >= size && (best < 0 || im.Width < imgs[best].Width) {
			best = i
		}
	}
	if best >= 0 {
		return imgs[best]
	}
	for i, im := range imgs {
		if best < 0 || im.Width > imgs[best].Width {
			best = i
		}
	}
	return imgs[best]
}
