package middleware

import (
	"github.com/gofiber/fiber/v3"
)

// TrustedRequestID removes an incoming X-Request-ID unless the request comes from a
// proxy that TRUSTED_PROXIES names (proxiesListed, and c.IsProxyTrusted()), so the
// requestid middleware after it generates the ID. Fiber's requestid keeps any
// valid incoming ID, and the ID ends up in the access log and the audit log, where
// a client must not choose it. A listed proxy may pass on the ID it gave the
// request, so the proxy's log and the app's line up. TRUSTED_PROXY_HEADER without
// TRUSTED_PROXIES trusts every address for the client IP; a request ID from such a
// request is still dropped.
func TrustedRequestID(proxiesListed bool) fiber.Handler {
	return func(c fiber.Ctx) error {
		if !proxiesListed || !c.IsProxyTrusted() {
			c.Request().Header.Del(fiber.HeaderXRequestID)
		}
		return c.Next()
	}
}
