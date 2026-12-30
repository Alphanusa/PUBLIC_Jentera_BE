package middleware

import (
	"log/slog"
	"time"

	"github.com/gofiber/fiber/v3"
)

// AccessLog writes one logfmt line per request:
//
//	level=INFO msg=request status=200 latency_ms=1.234 ip=... method=GET path=/v1/user request_id=...
//
// 5xx is logged at ERROR and 4xx at WARN, so `| logfmt | level="ERROR"` in Loki
// finds failing requests. The query string is left out because it can carry tokens.
// Successful probe requests (probePaths) are not logged, but still counted in the
// metrics.
func AccessLog() fiber.Handler {
	return func(c fiber.Ctx) error {
		start := time.Now()

		// A panic passes through here on its way to the recover middleware, which
		// answers 500. Log that request too, then let the panic continue.
		defer func() {
			if r := recover(); r != nil {
				logRequest(c, start, fiber.StatusInternalServerError)
				panic(r)
			}
		}()

		// Let the error handler write the response first, so the logged status is
		// the one the client gets (same approach as Fiber's logger middleware).
		if err := c.Next(); err != nil {
			if handlerErr := c.App().ErrorHandler(c, err); handlerErr != nil {
				_ = c.SendStatus(fiber.StatusInternalServerError)
			}
		}

		logRequest(c, start, c.Response().StatusCode())
		return nil
	}
}

// probePaths are called by Docker, Dokploy, or Kubernetes every few seconds; a log
// line for each success would bury the real requests. Failed probes are logged.
var probePaths = map[string]bool{"/health": true, "/livez": true, "/readyz": true}

func logRequest(c fiber.Ctx, start time.Time, status int) {
	level := slog.LevelInfo
	switch {
	case status >= fiber.StatusInternalServerError:
		level = slog.LevelError
	case status >= fiber.StatusBadRequest:
		level = slog.LevelWarn
	}

	elapsed := time.Since(start)
	observeRequest(c, status, elapsed)
	if status >= fiber.StatusOK && status < fiber.StatusMultipleChoices && probePaths[c.Path()] {
		return
	}

	slog.LogAttrs(c.Context(), level, "request",
		slog.Int("status", status),
		slog.Float64("latency_ms", float64(elapsed.Microseconds())/1000),
		slog.String("ip", c.IP()),
		slog.String("method", c.Method()),
		slog.String("path", c.Path()),
		slog.String("request_id", c.GetRespHeader(fiber.HeaderXRequestID)),
	)
}
