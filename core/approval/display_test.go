package approval

import "testing"

func TestCommandShowsWhatCannotBeSeen(t *testing.T) {
	for _, tc := range []struct {
		argv   []string
		want   string
		hidden bool
	}{
		{[]string{"apt", "install", "-y", "nginx=1.24"}, "apt install -y nginx=1.24", false},
		{[]string{"bash", "-c", "echo 'a b'"}, `bash -c 'echo '\''a b'\'''`, false},
		{[]string{"rm", ""}, "rm ''", false},
		{[]string{"rm", "a; id"}, "rm 'a; id'", false},
		{[]string{"echo", "a\u202eb"}, `echo 'a\u{202e}b'`, true},
		{[]string{"echo", "a\u200bb", "x\ny", "\x1b[2J"}, `echo 'a\u{200b}b' 'x\u{000a}y' '\u{001b}[2J'`, true},
		{[]string{"echo", "a\u00a0b", "\u3164", "\u2800"}, `echo 'a\u{00a0}b' '\u{3164}' '\u{2800}'`, true},
		{[]string{"echo", "é漢字"}, "echo 'é漢字'", false},
	} {
		if got, hidden := command(tc.argv); got != tc.want || hidden != tc.hidden {
			t.Errorf("command(%q) = %s, %v; want %s, %v", tc.argv, got, hidden, tc.want, tc.hidden)
		}
	}
}
