package mcp

import (
	"bytes"
	"regexp"
	"strings"
	"unicode/utf8"
)

// escapes are the control sequences of terminals: CSI, the strings (OSC, DCS, PM, APC,
// SOS), and the short ones.
var escapes = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b[\]PX^_](?s:.*?)(?:\x07|\x1b\\)|\x1b[ -/]*[0-~]`)

// unfinished is the start of a sequence at the end of a chunk.
var unfinished = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*|[\]PX^_][^\x07\x1b]*\x1b?|[ -/]*)?$`)

// whole returns how much of p can be shown now: not half an escape sequence or
// character. More of them is in the next chunk.
func whole(p []byte) int {
	n := len(p)
	if at := unfinished.FindIndex(p); at != nil && n-at[0] < 4096 {
		n = at[0]
	}
	for i := 1; i <= 3 && i <= n; i++ {
		if utf8.RuneStart(p[n-i]) {
			if !utf8.FullRune(p[n-i : n]) {
				n -= i
			}
			break
		}
	}
	return n
}

// plain turns terminal output into text for a model: without colors and cursor moves, and
// of a line that was drawn over again only the last version.
func plain(p []byte) string {
	text := string(escapes.ReplaceAll(p, nil))
	text = strings.ReplaceAll(strings.ToValidUTF8(text, "\uFFFD"), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		line = strings.TrimRight(line, "\r")
		var shown []rune
		for _, r := range line[strings.LastIndexByte(line, '\r')+1:] {
			switch {
			case r == '\t' || r >= ' ' && r != 0x7f:
				shown = append(shown, r)
			case r == '\b' && len(shown) > 0:
				shown = shown[:len(shown)-1]
			}
		}
		lines[i] = string(shown)
	}
	return strings.Join(lines, "\n")
}

// last returns the end of a text, at most max bytes, from the start of a line if one is near.
func last(text string, max int) (end string, cut bool) {
	if len(text) <= max {
		return text, false
	}
	text = text[len(text)-max:]
	if at := strings.IndexByte(text, '\n'); at >= 0 && at < max/2 {
		text = text[at+1:]
	}
	return strings.ToValidUTF8(text, ""), true
}

// typed turns text into what a keyboard sends: Enter is a carriage return.
func typed(text string) []byte {
	return bytes.ReplaceAll(bytes.ReplaceAll([]byte(text), []byte("\r\n"), []byte("\r")), []byte("\n"), []byte("\r"))
}

// keys are the names that send_keys knows besides Ctrl+A to Ctrl+Z and single characters.
var keys = map[string]string{
	"enter": "\r", "tab": "\t", "shift+tab": "\x1b[Z", "escape": "\x1b", "space": " ", "backspace": "\x7f", "delete": "\x1b[3~",
	"up": "\x1b[A", "down": "\x1b[B", "right": "\x1b[C", "left": "\x1b[D", "home": "\x1b[H", "end": "\x1b[F",
	"pageup": "\x1b[5~", "pagedown": "\x1b[6~", "insert": "\x1b[2~",
	"f1": "\x1bOP", "f2": "\x1bOQ", "f3": "\x1bOR", "f4": "\x1bOS", "f5": "\x1b[15~", "f6": "\x1b[17~", "f7": "\x1b[18~", "f8": "\x1b[19~",
	"f9": "\x1b[20~", "f10": "\x1b[21~", "f11": "\x1b[23~", "f12": "\x1b[24~",
}

func key(name string) (string, bool) {
	if r := []rune(name); len(r) == 1 && r[0] >= ' ' && r[0] != 0x7f {
		return name, true
	}
	name = strings.ToLower(strings.ReplaceAll(name, "-", "+"))
	if letter, ok := strings.CutPrefix(name, "ctrl+"); ok && len(letter) == 1 && letter[0] >= 'a' && letter[0] <= 'z' {
		return string(letter[0] - 'a' + 1), true
	}
	sequence, ok := keys[name]
	return sequence, ok
}
