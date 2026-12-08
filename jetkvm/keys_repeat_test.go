package jetkvm

import "testing"

// A raw code whose hex digits are all decimal ("0x63") used to be read as the key "0"
// pressed 63 times, because the repeat suffix "x<N>" was split off first.
func TestRawCodeIsNotARepeat(t *testing.T) {
	cases := []struct {
		tok   string
		steps int
		code  byte
	}{
		{"0x63", 1, 0x63}, {"0x28", 1, 0x28}, {"0x63x2", 2, 0x63}, {"0x1b", 1, 0x1b},
		{"Downx3", 3, 0x51}, {"x", 1, 0x1b}, {"xx2", 2, 0x1b}, {"0x3", 3, 0x27},
	}
	for _, c := range cases {
		got, err := ParseSequence([]string{c.tok})
		if err != nil {
			t.Errorf("%s: %v", c.tok, err)
			continue
		}
		if len(got) != c.steps || got[0].Keys[0] != c.code {
			t.Errorf("%s: %d steps of code %#x, want %d of %#x", c.tok, len(got), got[0].Keys[0], c.steps, c.code)
		}
	}
}
