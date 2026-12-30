package middleware

import (
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestHTTPMetricsUseRoutePattern(t *testing.T) {
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })

	reg := prometheus.NewRegistry()
	RegisterHTTPMetrics(reg)
	httpRequests.Reset()
	httpDuration.Reset()

	app := fiber.New()
	app.Use(recover.New(), AccessLog())
	v1 := app.Group("/v1")
	v1.Get("/user/:id", func(c fiber.Ctx) error { return c.SendString(c.Params("id")) })
	v1.Get("/fail", func(c fiber.Ctx) error { return fiber.ErrBadRequest })
	v1.Get("/panic", func(c fiber.Ctx) error { panic("boom") })
	v1.Delete("/user/:id", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })

	for _, path := range []string{"/v1/user/1", "/v1/user/2", "/v1/fail", "/v1/panic", "/nope/123"} {
		if _, err := app.Test(httptest.NewRequest("GET", path, nil)); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	// Fiber reuses request buffers, so a label taken straight from c.Method() would
	// later read as part of another request's method ("DEL" instead of "GET").
	if _, err := app.Test(httptest.NewRequest("DELETE", "/v1/user/1", nil)); err != nil {
		t.Fatal(err)
	}

	want := `
# HELP http_requests_total HTTP requests by method, route pattern and status.
# TYPE http_requests_total counter
http_requests_total{method="DELETE",route="/v1/user/:id",status="204"} 1
http_requests_total{method="GET",route="/v1/fail",status="400"} 1
http_requests_total{method="GET",route="/v1/panic",status="500"} 1
http_requests_total{method="GET",route="/v1/user/:id",status="200"} 2
http_requests_total{method="GET",route="unmatched",status="404"} 1
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "http_requests_total"); err != nil {
		t.Error(err)
	}

	if n := testutil.CollectAndCount(httpDuration); n != 5 {
		t.Errorf("duration series = %d, want 5 (one per method and route)", n)
	}
}
