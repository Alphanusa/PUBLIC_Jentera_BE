package middleware

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/types"

	"github.com/gofiber/fiber/v3"
)

// A handler that waits on c.Context(), like a slow query, is stopped at the
// deadline and the client gets 503, also when the error it returns no longer
// wraps context.DeadlineExceeded (GORM joins a failed statement's error with the
// rollback's error as text).
func TestRequestTimeoutStopsWorkAndAnswers503(t *testing.T) {
	app := fiber.New(fiber.Config{ErrorHandler: common.AppErrorHandler})
	app.Use(RequestTimeout(50 * time.Millisecond))
	wait := func(c fiber.Ctx) error {
		select {
		case <-c.Context().Done():
			return c.Context().Err()
		case <-time.After(5 * time.Second):
			return nil
		}
	}
	app.Get("/slow", wait)
	app.Get("/joined", func(c fiber.Ctx) error {
		return fmt.Errorf("%v; conn closed", wait(c))
	})

	for _, path := range []string{"/slow", "/joined"} {
		start := time.Now()
		resp, err := app.Test(httptest.NewRequest("GET", path, nil), fiber.TestConfig{Timeout: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("%s took %v, want it stopped near the 50ms deadline", path, elapsed)
		}
		raw, _ := io.ReadAll(resp.Body)
		var body types.Response
		_ = json.Unmarshal(raw, &body)
		if resp.StatusCode != fiber.StatusServiceUnavailable || body.Error != "timeout" {
			t.Errorf("%s: got %d %s, want 503 timeout", path, resp.StatusCode, raw)
		}
	}
}

func TestRequestTimeoutZeroSetsNoDeadline(t *testing.T) {
	app := fiber.New()
	app.Use(RequestTimeout(0))
	app.Get("/", func(c fiber.Ctx) error {
		if _, ok := c.Context().Deadline(); ok {
			return c.SendStatus(fiber.StatusInternalServerError)
		}
		return c.SendStatus(fiber.StatusNoContent)
	})
	resp, err := app.Test(httptest.NewRequest("GET", "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusNoContent {
		t.Errorf("status %d, want 204 (no deadline)", resp.StatusCode)
	}
}

// The middleware stores its timeout, so common.Detach in a handler gets a fresh
// deadline of that length; with the timeout off it gets none.
func TestRequestTimeoutStoresItsLengthForDetach(t *testing.T) {
	for _, timeout := range []time.Duration{time.Minute, 0} {
		app := fiber.New()
		app.Use(RequestTimeout(timeout))
		app.Get("/", func(c fiber.Ctx) error {
			ctx, cancel := common.Detach(c.Context())
			defer cancel()
			deadline, ok := ctx.Deadline()
			if ok != (timeout > 0) || ok && time.Until(deadline) < timeout-time.Second {
				return c.Status(fiber.StatusInternalServerError).SendString(fmt.Sprintf("deadline %v (set: %v)", deadline, ok))
			}
			return c.SendStatus(fiber.StatusNoContent)
		})
		resp, err := app.Test(httptest.NewRequest("GET", "/", nil))
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != fiber.StatusNoContent {
			raw, _ := io.ReadAll(resp.Body)
			t.Errorf("timeout %v: detached context has %s, want a deadline only when the timeout is set", timeout, raw)
		}
	}
}
