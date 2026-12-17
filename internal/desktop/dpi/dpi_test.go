package dpi

import "testing"

func TestFromWParamReadsTheHighWord(t *testing.T) {
	for _, c := range []struct {
		wParam uintptr
		want   uint32
	}{
		{96<<16 | 96, 96},
		{144<<16 | 144, 144},
		{192<<16 | 120, 192}, // the high word, whatever the low one says
		{0, 0},
	} {
		if got := FromWParam(c.wParam); got != c.want {
			t.Errorf("FromWParam(%#x) = %d, want %d", c.wParam, got, c.want)
		}
	}
}
