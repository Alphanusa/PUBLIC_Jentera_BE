package controller

import (
	"context"

	"github.com/gofiber/fiber/v3"

	"github.com/alphanusa/public_jentera_be/core/emergency"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
)

type postNote struct {
	Note string `json:"note" validate:"max=500"`
}

// Register registers the routes of the emergency stop.
func Register(api fiber.Router, svc *emergency.Service, auth *authmw.Auth) {
	router := api.Group("/emergency")
	router.Get("/", auth.Require(permission.SessionRead), func(c fiber.Ctx) error {
		return c.JSON(types.Response{Message: "Stop darurat", Data: svc.State(c.Context())})
	})
	change := func(message string, f func(context.Context, string) (emergency.State, error)) fiber.Handler {
		return func(c fiber.Ctx) error {
			var body postNote
			if err := c.Bind().Body(&body); err != nil {
				return err
			}
			state, err := f(c.Context(), body.Note)
			if err != nil {
				return err
			}
			return c.JSON(types.Response{Message: message, Data: state})
		}
	}
	router.Post("/stop", auth.Require(permission.SessionControl), change("Semua AI dihentikan", svc.Stop))
	router.Post("/resume", auth.Require(permission.SettingsManage), change("AI boleh bekerja lagi", svc.Resume))
}
