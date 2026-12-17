package tray

import (
	"bytes"
	"image/color"
	"image/png"
	"io/fs"
	"testing"

	desktopassets "github.com/team-mintc/ccdaddy/assets/desktop"
	"github.com/team-mintc/ccdaddy/internal/desktop/ico"
)

// TestTheShippedIconsLoad reads the artwork the binary embeds, through the
// same loaders the backends use, so a renamed or broken asset fails here
// rather than at a user's logon.
func TestTheShippedIconsLoad(t *testing.T) {
	pixmaps, err := loadPixmaps(desktopassets.Tray)
	if err != nil {
		t.Fatalf("loadPixmaps: %v", err)
	}
	icos, err := loadICOs(desktopassets.Tray)
	if err != nil {
		t.Fatalf("loadICOs: %v", err)
	}
	for _, s := range States() {
		pms := pixmaps[s]
		if len(pms) != len(linuxIconSizes) {
			t.Fatalf("%s: %d pixmaps", s.Name(), len(pms))
		}
		for i, pm := range pms {
			want := int32(linuxIconSizes[i])
			if pm.Width != want || pm.Height != want || len(pm.Pixels) != int(4*want*want) {
				t.Errorf("%s pixmap %d is %dx%d with %d bytes", s.Name(), i, pm.Width, pm.Height, len(pm.Pixels))
			}
		}
		if im := ico.Pick(icos[s], 16); im.Width != 16 {
			t.Errorf("%s.ico has no 16px image (picked %d)", s.Name(), im.Width)
		}
	}
}

// TestPixmapsAreARGBInNetworkOrder checks the conversion pixel by pixel
// against the PNG decoder: alpha first, straight (not premultiplied).
func TestPixmapsAreARGBInNetworkOrder(t *testing.T) {
	b, err := fs.ReadFile(desktopassets.Tray, pngPath(StateWarn, 22))
	if err != nil {
		t.Fatal(err)
	}
	src, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	pm, err := decodePixmap(b)
	if err != nil {
		t.Fatal(err)
	}
	r := src.Bounds()
	checked := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			c := color.NRGBAModel.Convert(src.At(x, y)).(color.NRGBA)
			i := 4 * ((y-r.Min.Y)*r.Dx() + (x - r.Min.X))
			got := pm.Pixels[i : i+4]
			if got[0] != c.A || got[1] != c.R || got[2] != c.G || got[3] != c.B {
				t.Fatalf("pixel (%d,%d) = %v, want ARGB %v", x, y, got, c)
			}
			if c.A != 0 && c.A != 255 {
				checked++
			}
		}
	}
	if checked == 0 {
		t.Log("no partly transparent pixel in this asset; the straight-alpha half is untested by it")
	}
}
