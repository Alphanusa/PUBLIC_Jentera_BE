package approval

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// hidden reports whether r can be missed or misread on a screen: control characters,
// characters that change the text direction, unusual spaces, and letters that show as
// nothing.
func hidden(r rune) bool {
	return !unicode.IsPrint(r) || r == unicode.ReplacementChar || unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) ||
		unicode.Is(unicode.Variation_Selector, r) || r == '\u2800'
}

// visible writes hidden characters as \u{202e}.
func visible(s string) (text string, found bool) {
	var b strings.Builder
	for _, r := range s {
		if hidden(r) {
			found = true
			fmt.Fprintf(&b, `\u{%04x}`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String(), found
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// command shows argv as one line in which every argument can be told apart.
func command(argv []string) (text string, found bool) {
	words := make([]string, len(argv))
	for i, arg := range argv {
		word, f := visible(arg)
		if !plainWord.MatchString(word) {
			word = "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
		}
		words[i], found = word, found || f
	}
	return strings.Join(words, " "), found
}
