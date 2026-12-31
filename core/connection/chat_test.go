package connection

import (
	"strings"
	"testing"
	"time"
)

func TestWorkFolder(t *testing.T) {
	day := time.Date(2026, 12, 31, 9, 0, 0, 0, time.Local)
	for name, want := range map[string]string{
		"Toko Online":                   "toko-online",
		"PUBLIC_Jentera_BE":             "public-jentera-be",
		`../../etc`:                     "etc",
		`C:\Kerja\Déwi's "app" $(x)`:    "c-kerja-déwi-s-app-x",
		"_tanpa-project":                "tanpa-project",
		"プロジェクト 2":                      "プロジェクト-2",
		"...":                           "tanpa-nama",
		"":                              "tanpa-nama",
		strings.Repeat("a", 59) + " bc": strings.Repeat("a", 59),
	} {
		if got := (&ChatRecord{ProjectOriginal: &name, OriginalLabel: "x", CreatedAt: day}).WorkFolder(); got != want {
			t.Errorf("project %q works in %q, want %q", name, got, want)
		}
		if got := (&ChatRecord{OriginalLabel: name, CreatedAt: day}).WorkFolder(); got != "_tanpa-project/2026-12-31-"+want {
			t.Errorf("chat %q works in %q", name, got)
		}
	}
}
