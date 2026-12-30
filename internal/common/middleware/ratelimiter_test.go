package middleware

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alphanusa/public_jentera_be/internal/common"

	"github.com/gofiber/fiber/v3"
)

// failingCache is a cache whose counter fails, like Redis when it is down.
type failingCache struct{ common.CacheProvider }

func (failingCache) Incr(context.Context, string, time.Duration) (int64, error) {
	return 0, errors.New("redis: connection refused")
}

// When the cache fails the request goes through, since refusing every login
// would be worse, but the log says so: the limit is off until the cache answers.
// It says so at most once per cacheFailureLogInterval, with the number of requests
// let through since the last warning, so an outage does not log a line per request.
func TestRateLimiterWarnsWhenTheCacheFails(t *testing.T) {
	var buf bytes.Buffer
	common.InitLogger()
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	savedInterval := cacheFailureLogInterval
	cacheFailureLogInterval = 100 * time.Millisecond
	t.Cleanup(func() {
		slog.SetDefault(saved)
		cacheFailureLogInterval = savedInterval
	})

	app := fiber.New()
	app.Post("/users/:id/login", RateLimiter(RateLimiterConfig{Cache: failingCache{}}), func(c fiber.Ctx) error {
		return c.SendString("ok")
	})
	send := func(n int) {
		for range n {
			resp, err := app.Test(httptest.NewRequest("POST", "/users/42/login", nil))
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != fiber.StatusOK {
				t.Errorf("status = %d, want 200: a cache error lets the request through", resp.StatusCode)
			}
		}
	}
	warnings := func() []string {
		var lines []string
		for line := range strings.Lines(buf.String()) {
			if strings.Contains(line, "level=WARN") {
				lines = append(lines, line)
			}
		}
		return lines
	}

	send(3)
	time.Sleep(150 * time.Millisecond)
	send(2)
	got := warnings()
	if len(got) != 2 {
		t.Fatalf("got %d warnings %q, want 2: the first failure and the first after the interval", len(got), got)
	}
	for i, allowed := range []string{"allowed=1", "allowed=3"} { // 3: two held back, then this one
		for _, want := range []string{"route=/users/:id/login", allowed, `error="redis: connection refused"`} {
			if !strings.Contains(got[i], want) {
				t.Errorf("warning %d %q does not contain %q", i+1, got[i], want)
			}
		}
	}
}
