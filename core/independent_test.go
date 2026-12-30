package core

import (
	"os/exec"
	"strings"
	"testing"
)

// The desktop app will use these packages without a web server or PostgreSQL, so none
// of them may come to need one.
func TestCoreNeedsNoWebServerOrDatabase(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", "./...").Output()
	if err != nil {
		t.Fatal(err)
	}
	for dep := range strings.Lines(string(out)) {
		for _, refused := range []string{"/internal/common", "/internal/modules", "/internal/router", "gofiber", "fasthttp", "gorm.io", "jackc/pgx", "redis", "go-oidc"} {
			if strings.Contains(dep, refused) {
				t.Errorf("core depends on %s", strings.TrimSpace(dep))
			}
		}
	}
}
