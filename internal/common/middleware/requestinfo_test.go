package middleware

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/alphanusa/public_jentera_be/core"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/requestid"
)

// The context carries the trusted client IP (here from X-Forwarded-For, sent by a
// trusted proxy), the user agent, and the request ID the response carries.
func TestRequestInfoFillsTheContext(t *testing.T) {
	app := fiber.New(fiber.Config{
		ProxyHeader:        fiber.HeaderXForwardedFor,
		EnableIPValidation: true,
		TrustProxy:         true,
		TrustProxyConfig:   fiber.TrustProxyConfig{Proxies: []string{"0.0.0.0/0"}},
	})
	app.Use(requestid.New(), RequestInfo())
	app.Get("/", func(c fiber.Ctx) error {
		return c.JSON(core.RequestInfoFrom(c.Context()))
	})

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set(fiber.HeaderXForwardedFor, "198.51.100.7")
	req.Header.Set(fiber.HeaderUserAgent, "e2e-agent/1.0")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	var info core.RequestInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	want := core.RequestInfo{IP: "198.51.100.7", UserAgent: "e2e-agent/1.0", RequestID: resp.Header.Get(fiber.HeaderXRequestID)}
	if info != want || want.RequestID == "" {
		t.Errorf("request info = %+v, want %+v with a request ID", info, want)
	}
}
