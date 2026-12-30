package middleware

import (
	"sync"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/log"
)

// WarnUntrustedProxyHeader logs one warning, the first time a request carries
// X-Forwarded-For. cmd/api installs it when TRUSTED_PROXY_HEADER is empty: the API
// then sits behind a proxy it was not told about, and every client gets the
// proxy's IP, so they all share one rate limit and the sessions and the audit log
// record the proxy instead of the client. The warning names the address the
// request came from, which is the proxy's, for TRUSTED_PROXIES.
func WarnUntrustedProxyHeader() fiber.Handler {
	var once sync.Once
	return func(c fiber.Ctx) error {
		if c.Get(fiber.HeaderXForwardedFor) != "" {
			once.Do(func() {
				log.Warnw("Requests carry X-Forwarded-For, but TRUSTED_PROXY_HEADER is empty, so every client gets the proxy's IP and they share one rate limit. Set TRUSTED_PROXY_HEADER and TRUSTED_PROXIES (README: Deploying behind a reverse proxy).",
					"proxy_ip", c.IP())
			})
		}
		return c.Next()
	}
}
