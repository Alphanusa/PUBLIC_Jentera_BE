package middleware

import (
	"strings"

	"template/internal/common"

	"github.com/gofiber/fiber/v3"
)

// RequestInfo stores the client IP, user agent, and request ID in the request's
// context (common.RequestInfoFrom), where the audit log reads them. The IP is
// c.IP(), so it honours TRUSTED_PROXY_HEADER and TRUSTED_PROXIES like the rate
// limiter and the session IPs. Install it after the requestid middleware, which
// sets the X-Request-ID header it reads.
func RequestInfo() fiber.Handler {
	return func(c fiber.Ctx) error {
		// Fiber's strings point into buffers it reuses after the request; the
		// context can outlive it (work that runs after the response), so copy them.
		c.SetContext(common.WithRequestInfo(c.Context(), common.RequestInfo{
			IP:        strings.Clone(c.IP()),
			UserAgent: strings.Clone(c.Get(fiber.HeaderUserAgent)),
			RequestID: strings.Clone(c.GetRespHeader(fiber.HeaderXRequestID)),
		}))
		return c.Next()
	}
}
