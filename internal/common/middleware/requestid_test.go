package middleware

import (
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/requestid"
)

// An incoming X-Request-ID is kept only from a proxy that TRUSTED_PROXIES names;
// otherwise the server makes its own. app.Test connects from 0.0.0.0.
func TestTrustedRequestID(t *testing.T) {
	trustAll := fiber.Config{TrustProxy: true, TrustProxyConfig: fiber.TrustProxyConfig{Proxies: []string{"0.0.0.0/0"}}}
	for _, tc := range []struct {
		name   string
		cfg    fiber.Config
		listed bool // TRUSTED_PROXIES is set
		keep   bool
	}{
		{"no trusted proxy", fiber.Config{}, false, false},
		{"from a proxy that is not listed", fiber.Config{TrustProxy: true, TrustProxyConfig: fiber.TrustProxyConfig{Proxies: []string{"10.0.0.0/8"}}}, true, false},
		// TRUSTED_PROXY_HEADER without TRUSTED_PROXIES: cmd/api trusts every address.
		{"every address trusted, none listed", trustAll, false, false},
		{"from a listed proxy", trustAll, true, true},
	} {
		app := fiber.New(tc.cfg)
		app.Use(TrustedRequestID(tc.listed), requestid.New())
		app.Get("/", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })

		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set(fiber.HeaderXRequestID, "chosen-by-the-client")
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		got := resp.Header.Get(fiber.HeaderXRequestID)
		if kept := got == "chosen-by-the-client"; kept != tc.keep || got == "" {
			t.Errorf("%s: X-Request-ID = %q, want the incoming one kept: %v", tc.name, got, tc.keep)
		}
	}
}
