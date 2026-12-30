package router

import (
	"context"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/alphanusa/public_jentera_be/api"
	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/approval"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/emergency"
	"github.com/alphanusa/public_jentera_be/core/files"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/recording"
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
	emergencycontroller "github.com/alphanusa/public_jentera_be/internal/modules/emergency/controller"
	emergencyrepo "github.com/alphanusa/public_jentera_be/internal/modules/emergency/repository"
	"github.com/alphanusa/public_jentera_be/internal/modules/events"
	filescontroller "github.com/alphanusa/public_jentera_be/internal/modules/files/controller"
	pushcontroller "github.com/alphanusa/public_jentera_be/internal/modules/push/controller"
	pushrepo "github.com/alphanusa/public_jentera_be/internal/modules/push/repository"
	pushservice "github.com/alphanusa/public_jentera_be/internal/modules/push/service"
	recordingcontroller "github.com/alphanusa/public_jentera_be/internal/modules/recording/controller"
	recordingrepo "github.com/alphanusa/public_jentera_be/internal/modules/recording/repository"
	servercontroller "github.com/alphanusa/public_jentera_be/internal/modules/server/controller"
	serverrepo "github.com/alphanusa/public_jentera_be/internal/modules/server/repository"
	settingscontroller "github.com/alphanusa/public_jentera_be/internal/modules/settings/controller"
	terminalcontroller "github.com/alphanusa/public_jentera_be/internal/modules/terminal/controller"
	terminalrepo "github.com/alphanusa/public_jentera_be/internal/modules/terminal/repository"
)

// RouterV1 builds every module and registers its routes under /v1.
func RouterV1(app *fiber.App, deps Deps) *Modules {
	env := common.ENV
	app.Use(authmw.CheckOrigin(env.PUBLIC_URL, "/v1/auth/app/token", "/v1/agent/connect"))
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
	recordings := recording.New(recordingrepo.New(deps.DB), deps.Vault, auditLog)
	terminals := terminal.New(terminalRepo, servers, auditLog, hub, recordings, env.SESSION_MAX_PER_SERVER)
	approvalRepo := approvalrepo.New(deps.DB)
	stop := emergency.New(emergencyrepo.New(deps.DB), auditLog, hub)
	approvals := approval.New(approvalRepo, servers, terminals, stop, auditLog, hub)
	stop.OnStop(approvals)
	pushes := pushservice.New(pushrepo.New(deps.DB), deps.Vault, env.PUBLIC_URL, common.IsDevelopment())
	approvals.OnPending(func(ctx context.Context, request *approval.Approval) {
		body := "Ada command yang menunggu persetujuan di " + request.Server.Name
		if request.Session != nil {
			body += ", sesi " + request.Session.Name
		}
		pushes.Send(ctx, pushservice.Notification{Permission: permission.SudoApprove, Kind: pushservice.KindApproval, ID: request.ID,
			Title: "Izin sudo diminta", Body: body, Path: "/izin?id=" + request.ID.String(), ExpiresAt: &request.ExpiresAt})
	})

	servers.OnSudo(approvals.Serve)
	servers.OnDeleted(terminals.ServerDeleted)
	servers.OnLocalControl(terminals.LocalControl)
	logins.OnPermissionsLost(func(ctx context.Context, user core.Ref, remaining permission.Set) {
		if !remaining.Has(permission.SessionControl) {
			terminals.ReleaseAll(ctx, user)
		}
	})

	authcontroller.Register(router, logins, auth, deps.Cache, env.PUBLIC_URL, loginMaxTime)
	servercontroller.RegisterInstall(app, servers)
	servercontroller.Register(router, servers, auth)
	servercontroller.RegisterAgent(deps.Lifetime, router, servers, deps.Cache)
	filescontroller.Register(router, files.New(servers, auditLog), auth)
	terminalcontroller.Register(deps.Lifetime, router, terminals, terminalRepo, auth)
	approvalcontroller.Register(router, approvals, approvalRepo, auth, logins)
	recordingcontroller.Register(router, recordings, terminals, auth)
	settingscontroller.Register(router, approvals, recordings, auth, logins)
	pushcontroller.Register(router, pushes, auth)
	emergencycontroller.Register(router, stop, auth)
	auditcontroller.Register(router, auditRepo, auth)
	events.Register(deps.Lifetime, router, hub, auth)

	return &Modules{Audit: auditLog, Logins: logins, Servers: servers, Terminals: terminals, Approvals: approvals, Emergency: stop, Recordings: recordings, Push: pushes}
}
