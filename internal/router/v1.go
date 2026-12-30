package router

import (
	"context"
	"slices"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/alphanusa/public_jentera_be/api"
	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/approval"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/emergency"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/core/terminal"
	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	approvalcontroller "github.com/alphanusa/public_jentera_be/internal/modules/approval/controller"
	approvalrepo "github.com/alphanusa/public_jentera_be/internal/modules/approval/repository"
	auditcontroller "github.com/alphanusa/public_jentera_be/internal/modules/audit/controller"
	auditrepo "github.com/alphanusa/public_jentera_be/internal/modules/audit/repository"
	authcontroller "github.com/alphanusa/public_jentera_be/internal/modules/auth/controller"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
	authrepo "github.com/alphanusa/public_jentera_be/internal/modules/auth/repository"
	authservice "github.com/alphanusa/public_jentera_be/internal/modules/auth/service"
	connectioncontroller "github.com/alphanusa/public_jentera_be/internal/modules/connection/controller"
	connectionrepo "github.com/alphanusa/public_jentera_be/internal/modules/connection/repository"
	emergencycontroller "github.com/alphanusa/public_jentera_be/internal/modules/emergency/controller"
	emergencyrepo "github.com/alphanusa/public_jentera_be/internal/modules/emergency/repository"
	"github.com/alphanusa/public_jentera_be/internal/modules/events"
	"github.com/alphanusa/public_jentera_be/internal/modules/oauth"
	servercontroller "github.com/alphanusa/public_jentera_be/internal/modules/server/controller"
	serverrepo "github.com/alphanusa/public_jentera_be/internal/modules/server/repository"
	terminalcontroller "github.com/alphanusa/public_jentera_be/internal/modules/terminal/controller"
	terminalrepo "github.com/alphanusa/public_jentera_be/internal/modules/terminal/repository"
)

// RouterV1 builds every module and registers its routes under /v1.
func RouterV1(app *fiber.App, deps Deps) *Modules {
	env := common.ENV
	app.Use(authmw.CheckOrigin(env.PUBLIC_URL, slices.Concat([]string{"/v1/auth/app/token", "/v1/agent/connect", "/mcp"}, oauth.Paths)...))
	router := app.Group("/v1")
	router.Get("/info", func(c fiber.Ctx) error {
		return c.JSON(types.Response{Message: "Jentera", Data: fiber.Map{"name": env.JENTERA_NAME, "api_version": api.Version(), "apps_url": env.APPS_URL}})
	})
	hub := core.NewEvents()

	auditRepo := auditrepo.New(deps.DB)
	auditLog := audit.New(auditRepo)

	loginMaxTime := time.Duration(env.LOGIN_MAX_DAYS) * 24 * time.Hour
	logins := authservice.New(authrepo.New(deps.DB), deps.Provider, deps.Cache, deps.Vault, auditLog, authservice.Config{
		PublicURL: env.PUBLIC_URL, ACRBasic: env.OIDC_ACR_BASIC, ACRMFA: env.OIDC_ACR_MFA,
		CheckEvery: time.Duration(env.PERMISSION_CHECK_MINUTES) * time.Minute, LoginMaxTime: loginMaxTime,
	})
	auth := authmw.New(logins)

	servers := server.New(serverrepo.New(deps.DB), deps.Vault, auditLog, hub, deps.Agent, env.JENTERA_NAME, env.PUBLIC_URL)
	terminalRepo := terminalrepo.New(deps.DB)
	terminals := terminal.New(terminalRepo, servers, auditLog, hub, env.SESSION_MAX_PER_SERVER)
	approvalRepo := approvalrepo.New(deps.DB)
	stop := emergency.New(emergencyrepo.New(deps.DB), auditLog, hub)
	approvals := approval.New(approvalRepo, servers, terminals, stop, auditLog, hub)
	stop.OnStop(approvals)

	servers.OnSudo(approvals.Serve)
	servers.OnDeleted(terminals.ServerDeleted)
	logins.OnPermissionsLost(func(ctx context.Context, user core.Ref, remaining permission.Set) {
		if !remaining.Has(permission.SessionControl) {
			terminals.ReleaseAll(ctx, user)
		}
	})

	connections := connection.New(connectionrepo.New(deps.DB), logins, servers.Name, auditLog, hub)
	logins.OnEnd(connections.HasOwner)
	apps := oauth.New(oauth.NewRepository(deps.DB), connections, oauth.NewDocumentClient(), env.PUBLIC_URL)

	authcontroller.Register(router, logins, auth, deps.Cache, env.PUBLIC_URL, loginMaxTime)
	servercontroller.RegisterInstall(app, servers)
	servercontroller.Register(router, servers, auth)
	terminalcontroller.Register(deps.Lifetime, router, terminals, terminalRepo, auth)
	approvalcontroller.Register(router, approvals, approvalRepo, auth, logins)
	emergencycontroller.Register(router, stop, auth)
	connectioncontroller.Register(router, connections, auth)
	oauth.Register(app, router, apps, auth, deps.Cache)
	auditcontroller.Register(router, auditRepo, auth)
	events.Register(deps.Lifetime, router, hub, auth)

	return &Modules{Audit: auditLog, Logins: logins, Servers: servers, Terminals: terminals, Approvals: approvals, Emergency: stop, Apps: apps}
}
