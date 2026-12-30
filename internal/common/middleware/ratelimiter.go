package middleware

import (
	"sync/atomic"
	"time"

	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/types"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/log"
)

type RateLimiterConfig struct {
	// Cache stores the counters. Required.
	Cache common.CacheProvider
	// Max number of requests within the window
	Max int
	// Window duration
	Window time.Duration
	// KeyGenerator returns the key to rate-limit by (default: IP)
	KeyGenerator func(c fiber.Ctx) string
}

// cacheFailureLogInterval is the least time between two warnings of one rate
// limiter about a failing cache, so an outage does not log a line per request.
var cacheFailureLogInterval = 30 * time.Second

// RateLimiter creates a rate limiter middleware backed by the cache provider.
// Works with both Redis and Memory cache — no external dependency required.
func RateLimiter(config RateLimiterConfig) fiber.Handler {
	if config.Max <= 0 {
		config.Max = 10
	}
	if config.Window <= 0 {
		config.Window = 1 * time.Minute
	}
	if config.KeyGenerator == nil {
		config.KeyGenerator = func(c fiber.Ctx) string {
			return c.IP()
		}
	}

	// The requests let through because the cache failed since the last warning, and
	// when that warning was logged (Unix nanoseconds).
	var allowed, warnedAt atomic.Int64

	return func(c fiber.Ctx) error {
		key := "ratelimit:" + config.KeyGenerator(c)

		// Fixed window: the counter starts on the first request and expires after
		// Window. Incr is atomic, so concurrent requests cannot slip past Max.
		count, err := config.Cache.Incr(c.Context(), key, config.Window)
		if err != nil {
			// Let the request through rather than refuse everyone while the cache is
			// down, but say so: the limit is off until the cache answers again.
			allowed.Add(1)
			now, last := time.Now().UnixNano(), warnedAt.Load()
			if now-last >= int64(cacheFailureLogInterval) && warnedAt.CompareAndSwap(last, now) {
				log.Warnw("Rate limit counter failed, allowing requests",
					"route", c.Route().Path, "allowed", allowed.Swap(0), "error", err)
			}
			return c.Next()
		}

		if count > int64(config.Max) {
			return c.Status(fiber.StatusTooManyRequests).JSON(types.Response{
				Message: "Too many requests",
				Error:   "Please try again later",
			})
		}

		return c.Next()
	}
}
