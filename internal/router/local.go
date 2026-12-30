package router

import (
	"context"

	"github.com/alphanusa/public_jentera_be/api"
	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	auditrepo "github.com/alphanusa/public_jentera_be/internal/modules/audit/repository"
	authcontroller "github.com/alphanusa/public_jentera_be/internal/modules/auth/controller"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
	authservice "github.com/alphanusa/public_jentera_be/internal/modules/auth/service"
	pushservice "github.com/alphanusa/public_jentera_be/internal/modules/push/service"

	"github.com/gofiber/fiber/v3"
)

// owner is the only user of the Local workspace, who may do everything.
type owner authservice.Identity

func (o owner) Identify(context.Context, string) (authservice.Identity, error) {
	return authservice.Identity(o), nil
}

func (o owner) OnConfirmed(string, authservice.ConfirmedFunc) {}

// RequireConfirmation refuses, because there is no login to repeat. Only the setting for
// it gets here, which then stays off.
func (o owner) RequireConfirmation(context.Context, authservice.Identity, string, authservice.Action, string) error {
	return core.Conflict("confirmation_unsupported", "Workspace Lokal tidak punya login untuk diulang")
}

// Local is what the Local workspace of the desktop app needs besides Deps.
type Local struct {
	Name        string // what servers call this Jentera
	User        core.Ref
	MaxSessions int
	Install     server.InstallFunc
}

// RouterLocal registers the routes of the Local workspace: those of RouterV1 without
// logins. Whoever reaches app is the user, so only the desktop app itself may.
func RouterLocal(app *fiber.App, deps Deps, local Local) *Modules {
	router := app.Group("/v1")
	router.Get("/info", func(c fiber.Ctx) error {
		return c.JSON(types.Response{Message: "Jentera", Data: fiber.Map{"name": local.Name, "api_version": api.Version(), "apps_url": ""}})
	})
	user := owner{User: local.User, Permissions: permission.All}
	auth := authmw.New(user)
	router.Get("/auth/me", auth.Login(), func(c fiber.Ctx) error { return authcontroller.Me(c, true) })
	router.Get("/auth/logins", auth.Login(), func(c fiber.Ctx) error {
		return c.JSON(types.Response{Message: "Perangkat yang sedang masuk", Data: []any{}})
	})
	modules := register(router, deps, setup{name: local.Name, maxSessions: local.MaxSessions, notify: func(context.Context, pushservice.Notification) {}}, audit.New(auditrepo.New(deps.DB)), auth, user)
	modules.Servers.InstallWith(local.Install)
	return modules
}
