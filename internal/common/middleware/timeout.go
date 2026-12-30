package middleware

import (
	"context"
	"time"

	"github.com/alphanusa/public_jentera_be/internal/common"

	"github.com/gofiber/fiber/v3"
)

// RequestTimeout gives every request a deadline. Database queries and SSH commands
// run with c.Context() stop when it passes, and the error they return is answered with
// 503 (see common.InternalError). Fiber never cancels c.Context() by itself, not even
// when the client disconnects. A timeout of zero or less sets no deadline. The timeout
// is also stored in the context, so common.Detach gives the steps that must finish
// after an irreversible write a fresh deadline of the same length.
func RequestTimeout(timeout time.Duration) fiber.Handler {
	return func(c fiber.Ctx) error {
		if timeout <= 0 {
			return c.Next()
		}
		ctx, cancel := context.WithTimeout(common.WithRequestTimeout(c.Context(), timeout), timeout)
		defer cancel()
		c.SetContext(ctx)
		return c.Next()
	}
}
