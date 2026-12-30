package router

import (
	"context"
	"slices"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/adaptor"
	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/api"
	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/action"
	"github.com/alphanusa/public_jentera_be/core/approval"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/emergency"
	"github.com/alphanusa/public_jentera_be/core/files"
	"github.com/alphanusa/public_jentera_be/core/mcp"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/core/terminal"
	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	actioncontroller "github.com/alphanusa/public_jentera_be/internal/modules/action/controller"
	actionrepo "github.com/alphanusa/public_jentera_be/internal/modules/action/repository"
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
	filescontroller "github.com/alphanusa/public_jentera_be/internal/modules/files/controller"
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
	actionRepo := actionrepo.New(deps.DB)
	actions := action.New(actionRepo, servers, auditLog)
	approvals := approval.New(approvalRepo, servers, origins{terminals, actions}, stop, auditLog, hub)
	stop.OnStop(approvals)
	stop.OnStop(terminals)
	stop.OnStop(actions)
	terminals.OnHalted(stop.Changed)

	servers.OnSudo(approvals.Serve)
	servers.OnDeleted(terminals.ServerDeleted)
	servers.OnLocalControl(terminals.LocalControl)
	logins.OnPermissionsLost(func(ctx context.Context, user core.Ref, remaining permission.Set) {
		if !remaining.Has(permission.SessionControl) {
			terminals.ReleaseAll(ctx, user)
		}
	})

	connections := connection.New(connectionrepo.New(deps.DB), logins, servers.Name, auditLog, hub)
	logins.OnEnd(connections.HasOwner)
	connections.OnRenamed(func(ctx context.Context) { terminals.Refresh(ctx, nil) })
	connections.OnHandover(terminals.Handover)
	connections.OnRevoked(func(_ context.Context, id uuid.UUID) { actions.StopConnection(id) })
	apps := oauth.New(oauth.NewRepository(deps.DB), connections, oauth.NewDocumentClient(), env.PUBLIC_URL)

	serverFiles := files.New(servers, auditLog)
	tools := mcp.New(mcp.Deps{Files: serverFiles, Tokens: apps, Connections: connections, Servers: servers, Terminals: terminals, Sessions: terminalRepo.Recent, Actions: actions,
		Approvals: approvals, Emergency: stop, AuditLog: auditRepo.OfConnection, Name: env.JENTERA_NAME, Version: api.Version(), MetadataURL: env.PUBLIC_URL + oauth.MetadataPath})
	mcpHandler := adaptor.HTTPHandler(tools.Handler())
	app.Post("/mcp", mcpHandler)
	app.Get("/mcp", mcpHandler)
	app.Delete("/mcp", mcpHandler)

	authcontroller.Register(router, logins, auth, deps.Cache, env.PUBLIC_URL, loginMaxTime)
	servercontroller.RegisterInstall(app, servers)
	servercontroller.Register(router, servers, auth)
	servercontroller.RegisterAgent(deps.Lifetime, router, servers, deps.Cache)
	filescontroller.Register(router, serverFiles, auth)
	terminalcontroller.Register(deps.Lifetime, router, terminals, terminalRepo, auth)
	approvalcontroller.Register(router, approvals, approvalRepo, auth, logins)
	emergencycontroller.Register(router, stop, auth)
	connectioncontroller.Register(router, connections, auth)
	oauth.Register(app, router, apps, auth, deps.Cache)
	actioncontroller.Register(router, actionRepo, auth)
	auditcontroller.Register(router, auditRepo, auth)
	events.Register(deps.Lifetime, router, hub, auth)

	return &Modules{Audit: auditLog, Logins: logins, Servers: servers, Terminals: terminals, Approvals: approvals, Emergency: stop, Apps: apps, Actions: actions}
}

// origins finds the session or command that asks for sudo.
type origins struct {
	terminals *terminal.Service
	actions   *action.Service
}

func (o origins) Origin(ctx context.Context, serverID uuid.UUID, sessionID, loginID string) approval.Origin {
	if via, ok := o.actions.Origin(serverID, sessionID); ok {
		return approval.Origin{Check: "unknown", Via: via}
	}
	return o.terminals.Origin(ctx, serverID, sessionID, loginID)
}
