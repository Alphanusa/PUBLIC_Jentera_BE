package middleware

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/gofiber/fiber/v3/middleware/requestid"
)

// TestAccessLogStatus uses the same chain order as cmd/api: recover, requestid,
// access log, handler.
func TestAccessLogStatus(t *testing.T) {
	var buf bytes.Buffer
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })

	app := fiber.New()
	app.Use(recover.New(), requestid.New(), AccessLog())
	app.Get("/ok", func(c fiber.Ctx) error { return c.SendString("ok") })
	app.Get("/bad", func(c fiber.Ctx) error { return fiber.ErrBadRequest })
	app.Get("/fail", func(c fiber.Ctx) error { return errors.New("db down") })
	app.Get("/panic", func(c fiber.Ctx) error { panic("boom") })

	for _, tc := range []struct {
		path, level string
		status      int
	}{
		{"/ok?token=secret", "INFO", 200},
		{"/bad", "WARN", 400},
		{"/fail", "ERROR", 500},
		{"/panic", "ERROR", 500},
		{"/missing", "WARN", 404},
	} {
		buf.Reset()
		resp, err := app.Test(httptest.NewRequest("GET", tc.path, nil))
		if err != nil {
			t.Fatalf("%s: %v", tc.path, err)
		}
		if resp.StatusCode != tc.status {
			t.Errorf("%s: client got %d, want %d", tc.path, resp.StatusCode, tc.status)
		}
		line := buf.String()
		want := fmt.Sprintf("level=%s msg=request status=%d", tc.level, tc.status)
		if !strings.Contains(line, want) || !strings.Contains(line, "request_id=") {
			t.Errorf("%s: log %q does not contain %q and a request_id", tc.path, line, want)
		}
		if strings.Contains(line, "secret") {
			t.Errorf("%s: query string leaked into the log: %q", tc.path, line)
		}
	}
}

// Probes are called every few seconds: a success is not logged, a failure is.
func TestAccessLogSkipsSuccessfulProbes(t *testing.T) {
	var buf bytes.Buffer
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })

	ready := true
	app := fiber.New()
	app.Use(AccessLog())
	app.Get("/health", func(c fiber.Ctx) error { return c.SendString("ok") })
	app.Get("/livez", func(c fiber.Ctx) error { return c.SendString("ok") })
	app.Get("/readyz", func(c fiber.Ctx) error {
		if !ready {
			return c.SendStatus(fiber.StatusServiceUnavailable)
		}
		return c.SendString("ok")
	})
	app.Get("/v1/ok", func(c fiber.Ctx) error { return c.SendString("ok") })

	for _, tc := range []struct {
		path   string
		ready  bool
		logged bool
	}{
		{"/health", true, false},
		{"/livez", true, false},
		{"/readyz", true, false},
		{"/readyz", false, true},
		{"/v1/ok", true, true},
	} {
		buf.Reset()
		ready = tc.ready
		if _, err := app.Test(httptest.NewRequest("GET", tc.path, nil)); err != nil {
			t.Fatalf("%s: %v", tc.path, err)
		}
		if logged := strings.Contains(buf.String(), "msg=request"); logged != tc.logged {
			t.Errorf("%s (ready=%v): logged = %v, want %v; log %q", tc.path, tc.ready, logged, tc.logged, buf.String())
		}
	}
}
