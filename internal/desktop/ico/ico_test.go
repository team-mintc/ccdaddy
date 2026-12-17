package ico

import (
	"encoding/binary"
	"testing"

	desktopassets "github.com/team-mintc/ccdaddy/assets/desktop"
)

// file builds an .ico file holding one image per width, each image's bytes
// being its width repeated, so a test can tell which one came back.
func file(widths ...int) []byte {
	head := make([]byte, 6+16*len(widths))
	binary.LittleEndian.PutUint16(head[2:], 1)
	binary.LittleEndian.PutUint16(head[4:], uint16(len(widths)))
	var body []byte
	for i, w := range widths {
		e := head[6+16*i:]
		b := byte(w)
		if w == 256 {
			b = 0
		}
		e[0], e[1] = b, b
		img := []byte{byte(w), byte(w), byte(w)}
		binary.LittleEndian.PutUint32(e[8:], uint32(len(img)))
		binary.LittleEndian.PutUint32(e[12:], uint32(len(head)+len(body)))
		body = append(body, img...)
	}
	return append(head, body...)
}

func mustParse(t *testing.T, b []byte) []Image {
	t.Helper()
	imgs, err := Parse(b)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return imgs
}

func TestPickChoosesTheBestFit(t *testing.T) {
	imgs := mustParse(t, file(16, 32, 48, 256))
	for _, c := range []struct{ size, want int }{
		{16, 16}, {32, 32}, {48, 48},
		{24, 32},   // the smallest larger one scales down best
		{40, 48},   //
		{64, 256},  // 256 is stored as 0
		{512, 256}, // nothing larger: the largest
		{8, 16},
	} {
		img := Pick(imgs, c.size)
		if img.Width != c.want || img.Height != c.want || int(img.Data[0]) != c.want%256 {
			t.Errorf("Pick(%d) = %dx%d, want %d", c.size, img.Width, img.Height, c.want)
		}
	}
	// The directory's order is the file's, not the sizes'.
	if img := Pick(mustParse(t, file(16, 32, 24, 256)), 20); img.Width != 24 || img.Data[0] != 24 {
		t.Errorf("out of order, Pick(20) = %d, want 24", img.Width)
	}
	if img := Pick(mustParse(t, file(48, 16)), 4); img.Width != 16 {
		t.Errorf("below every size, Pick = %d, want the smallest, 16", img.Width)
	}
}

func TestParseRefusesMalformedFiles(t *testing.T) {
	good := file(32)
	pastEnd := append([]byte(nil), good...)
	binary.LittleEndian.PutUint32(pastEnd[6+12:], uint32(len(good)))
	huge := append([]byte(nil), good...)
	binary.LittleEndian.PutUint32(huge[6+8:], 0xFFFFFFFF)
	for name, data := range map[string][]byte{
		"empty":          nil,
		"png signature":  []byte("\x89PNG\r\n\x1a\n"),
		"cursor type":    {0, 0, 2, 0, 1, 0},
		"no images":      {0, 0, 1, 0, 0, 0},
		"truncated dir":  good[:10],
		"offset at end":  pastEnd,
		"size overflows": huge,
	} {
		if _, err := Parse(data); err == nil {
			t.Errorf("%s: Parse accepted it", name)
		}
	}
}

// TestShippedIconsFitEveryScale is the pick a scaled small icon gets from
// the artwork the binary embeds. The sizes are SM_CXSMICON as
// GetSystemMetricsForDpi reports it at each Windows scale step (16 px at
// 100%, growing in proportion); the tray .ico carries an image for each step
// up to 150%, and anything between or above takes the next larger image.
func TestShippedIconsFitEveryScale(t *testing.T) {
	for _, s := range []string{"ok", "switching", "warn", "error"} {
		b, err := desktopassets.Tray.ReadFile("tray/" + s + ".ico")
		if err != nil {
			t.Fatal(err)
		}
		imgs := mustParse(t, b)
		for _, c := range []struct {
			dpi         int
			small, want int
		}{
			{96, 16, 16},  // 100%
			{120, 20, 20}, // 125%
			{144, 24, 24}, // 150%
			{168, 28, 32}, // 175%: between images, the larger one
			{192, 32, 32}, // 200%
			{288, 48, 32}, // 300%: above every image, the largest
		} {
			if got := Pick(imgs, c.small).Width; got != c.want {
				t.Errorf("%s.ico at %d DPI (%d px): picked %d, want %d", s, c.dpi, c.small, got, c.want)
			}
		}
	}
	imgs := mustParse(t, desktopassets.AppICO)
	for _, c := range []struct{ size, want int }{{16, 16}, {20, 24}, {32, 32}, {40, 48}, {64, 64}} {
		if got := Pick(imgs, c.size).Width; got != c.want {
			t.Errorf("app.ico at %d px: picked %d, want %d", c.size, got, c.want)
		}
	}
}
