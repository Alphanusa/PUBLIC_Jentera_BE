package mcp

import "testing"

func TestPlain(t *testing.T) {
	for in, want := range map[string]string{
		"\x1b[32mok\x1b[0m\r\nnext\r\n":            "ok\nnext\n",
		"\x1b]0;title\x07$ ls\r\n":                 "$ ls\n",
		"\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\": "link",
		"10%\r50%\r100%\r\n":                       "100%\n",
		"ab\bc":                                    "ac",
		"\x1b(B\x1b[?25l\x1b[2J\x1b[H> hi":         "> hi",
		"a\x00b\x07":                               "ab",
	} {
		if got := plain([]byte(in)); got != want {
			t.Errorf("plain(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWhole(t *testing.T) {
	for in, want := range map[string]int{
		"abc": 3, "abc\x1b": 3, "abc\x1b[3": 3, "abc\x1b[31m": 8, "abc\x1b]0;ti": 3, "abc\x1b]0;t\x07": 9,
		"aé": 3, "a\xc3": 1, "a\xe2\x82": 1, "a€": 4, "a\xf0\x9f\x98": 1, "a😀": 5, "": 0, "\x80\x80\x80\x80": 4,
	} {
		if got := whole([]byte(in)); got != want {
			t.Errorf("whole(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestLast(t *testing.T) {
	for _, c := range []struct {
		in, want string
		cut      bool
	}{{"abcdef", "abcdef", false}, {"satu\ndua tiga", "ua tiga", true}, {"satu\ndua\ntiga4", "tiga4", true}, {"xxxx€bcdef", "bcdef", true}} {
		if got, cut := last(c.in, 7); got != c.want || cut != c.cut {
			t.Errorf("last(%q) = %q, %v", c.in, got, cut)
		}
	}
}

func TestKey(t *testing.T) {
	for in, want := range map[string]string{"Enter": "\r", "Ctrl+C": "\x03", "ctrl-d": "\x04", "y": "y", "Up": "\x1b[A", "Escape": "\x1b", "Shift+Tab": "\x1b[Z"} {
		if got, ok := key(in); !ok || got != want {
			t.Errorf("key(%q) = %q", in, got)
		}
	}
	for _, in := range []string{"", "ctrl+1", "Hyper", "rm -rf"} {
		if got, ok := key(in); ok {
			t.Errorf("key(%q) = %q", in, got)
		}
	}
}
