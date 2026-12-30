package recording

import "testing"

func TestComplete(t *testing.T) {
	for text, want := range map[string]int{"": 0, "abc": 3, "é": 2, "a\xc3": 1, "€": 3, "a\xe2\x82": 1, "a\xe2": 1, "\xf0\x9f\x98": 0, "😀": 4, "\x80\x80": 2, "\xff": 0} {
		if got := complete([]byte(text)); got != want {
			t.Errorf("complete(%q) = %d, want %d", text, got, want)
		}
	}
}
