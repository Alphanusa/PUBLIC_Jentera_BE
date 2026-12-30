package middleware

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alphanusa/public_jentera_be/internal/common"

	"github.com/gofiber/fiber/v3"
)

// Behind a proxy with TRUSTED_PROXY_HEADER empty, every client shared the proxy's
// IP without any sign in the log. The warning comes once per process, not once
// per request.
func TestWarnUntrustedProxyHeader(t *testing.T) {
	var buf bytes.Buffer
	common.InitLogger()
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })

	app := fiber.New()
	app.Use(WarnUntrustedProxyHeader())
	app.Get("/", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })
	send := func(forwardedFor string) {
		req := httptest.NewRequest("GET", "/", nil)
		if forwardedFor != "" {
			req.Header.Set(fiber.HeaderXForwardedFor, forwardedFor)
		}
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != fiber.StatusNoContent {
			t.Errorf("status = %d, want 204: the request goes through", resp.StatusCode)
		}
	}

	send("")
	if buf.Len() != 0 {
		t.Fatalf("warned for a request without X-Forwarded-For: %s", buf.String())
	}
	send("198.51.100.7")
	send("198.51.100.8")
	send("198.51.100.9")
	if n := strings.Count(buf.String(), "level=WARN"); n != 1 {
		t.Fatalf("%d warnings, want 1:\n%s", n, buf.String())
	}
	if !strings.Contains(buf.String(), "TRUSTED_PROXY_HEADER") || !strings.Contains(buf.String(), "proxy_ip=0.0.0.0") {
		t.Errorf("warning does not name the setting and the proxy's IP: %s", buf.String())
	}
}
