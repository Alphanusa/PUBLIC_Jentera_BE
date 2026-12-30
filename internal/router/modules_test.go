package router

import (
	"net/http/httptest"
	"testing"

	"template/internal/common"
	"template/internal/common/permission"

	"github.com/gofiber/fiber/v3"
)

// A module in modules gets its nodes into the catalog (Require panics on a node
// the catalog lacks) and its routes under /v1, like a built-in module.
func TestModulesRegisterThemselves(t *testing.T) {
	saved := modules
	t.Cleanup(func() { modules = saved })
	modules = append(modules, module{
		nodes: []permission.Node{{Name: "probe.probe.read", Description: "Read probes"}},
		register: func(m moduleDeps) {
			m.Router.Get("/probe", m.Auth.Authenticate(), m.Auth.Require("probe.probe.read"), func(c fiber.Ctx) error {
				return c.SendStatus(fiber.StatusOK)
			})
		},
	})

	app := fiber.New()
	Init(app, Deps{Centrifugo: common.NewCentrifugo()})

	res, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/probe", nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("GET /v1/probe without a token = %d, want 401 from the module's route", res.StatusCode)
	}
}
