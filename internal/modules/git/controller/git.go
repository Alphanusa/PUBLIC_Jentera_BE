package controller

import (
	"github.com/gofiber/fiber/v3"

	"github.com/alphanusa/public_jentera_be/core/git"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
	connectioncontroller "github.com/alphanusa/public_jentera_be/internal/modules/connection/controller"
)

type postGitHub struct {
	Organization string `json:"organization" validate:"max=100"`
	Back         string `json:"back" validate:"max=200"`
}

type postFinish struct {
	State string `json:"state" validate:"required,max=200"`
	Code  string `json:"code" validate:"required,max=200"`
}

// Register registers the routes with which a person connects GitHub. Git on a server asks
// through the SSH connection of that server, not here.
func Register(api fiber.Router, svc *git.Service, auth *authmw.Auth) {
	manage, viewer := auth.Require(permission.MCPManage), connectioncontroller.Viewer

	api.Get("/git/apps", manage, func(c fiber.Ctx) error {
		list, err := svc.List(c.Context(), viewer(c))
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Daftar koneksi git", Data: list})
	})
	api.Post("/git/github", manage, func(c fiber.Ctx) error {
		var body postGitHub
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		form, err := svc.Begin(c.Context(), body.Organization, body.Back)
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Formulir untuk GitHub", Data: form})
	})
	// What the page that GitHub sent the browser back to hands on.
	api.Post("/git/github/finish", manage, func(c fiber.Ctx) error {
		var body postFinish
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		app, err := svc.Finish(c.Context(), body.State, body.Code)
		if err != nil {
			return err
		}
		return c.Status(fiber.StatusCreated).JSON(types.Response{Message: "GitHub terhubung", Data: app})
	})
	api.Post("/git/apps/:id/check", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		app, err := svc.Check(c.Context(), viewer(c), p.Id)
		return "Koneksi git diperiksa", app, err
	}))
	api.Delete("/git/apps/:id", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		return "Koneksi git diputus", nil, svc.Delete(c.Context(), viewer(c), p.Id)
	}))
}
