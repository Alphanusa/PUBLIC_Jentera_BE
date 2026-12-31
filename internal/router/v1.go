package router

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/adaptor"
	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/api"
	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/action"
	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/core/approval"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/emergency"
	"github.com/alphanusa/public_jentera_be/core/files"
	"github.com/alphanusa/public_jentera_be/core/mcp"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/recording"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/core/task"
	"github.com/alphanusa/public_jentera_be/core/terminal"
	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	actioncontroller "github.com/alphanusa/public_jentera_be/internal/modules/action/controller"
	actionrepo "github.com/alphanusa/public_jentera_be/internal/modules/action/repository"
	aicontroller "github.com/alphanusa/public_jentera_be/internal/modules/ai/controller"
	airepo "github.com/alphanusa/public_jentera_be/internal/modules/ai/repository"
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
	pushcontroller "github.com/alphanusa/public_jentera_be/internal/modules/push/controller"
	pushrepo "github.com/alphanusa/public_jentera_be/internal/modules/push/repository"
	pushservice "github.com/alphanusa/public_jentera_be/internal/modules/push/service"
	recordingcontroller "github.com/alphanusa/public_jentera_be/internal/modules/recording/controller"
	recordingrepo "github.com/alphanusa/public_jentera_be/internal/modules/recording/repository"
	servercontroller "github.com/alphanusa/public_jentera_be/internal/modules/server/controller"
	serverrepo "github.com/alphanusa/public_jentera_be/internal/modules/server/repository"
	settingscontroller "github.com/alphanusa/public_jentera_be/internal/modules/settings/controller"
	taskcontroller "github.com/alphanusa/public_jentera_be/internal/modules/task/controller"
	taskrepo "github.com/alphanusa/public_jentera_be/internal/modules/task/repository"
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
	auditLog := audit.New(auditrepo.New(deps.DB))

	loginMaxTime := time.Duration(env.LOGIN_MAX_DAYS) * 24 * time.Hour
	logins := authservice.New(authrepo.New(deps.DB), deps.Provider, deps.Cache, deps.Vault, auditLog, authservice.Config{
		PublicURL: env.PUBLIC_URL, ACRBasic: env.OIDC_ACR_BASIC, ACRMFA: env.OIDC_ACR_MFA,
		CheckEvery: time.Duration(env.PERMISSION_CHECK_MINUTES) * time.Minute, LoginMaxTime: loginMaxTime,
	})
	auth := authmw.New(logins)
	authcontroller.Register(router, logins, auth, deps.Cache, env.PUBLIC_URL, loginMaxTime)

	pushes := pushservice.New(pushrepo.New(deps.DB), deps.Vault, env.PUBLIC_URL, common.IsDevelopment())
	pushcontroller.Register(router, pushes, auth)

	setup := setup{name: env.JENTERA_NAME, publicURL: env.PUBLIC_URL, maxSessions: env.SESSION_MAX_PER_SERVER, notify: pushes.Send}
	modules := register(router, deps, setup, auditLog, auth, logins)
	modules.Logins, modules.Push = logins, pushes
	servercontroller.RegisterInstall(app, modules.Servers)
	servercontroller.RegisterAgent(deps.Lifetime, router, modules.Servers, deps.Cache)
	logins.OnPermissionsLost(func(ctx context.Context, user core.Ref, remaining permission.Set) {
		if !remaining.Has(permission.SessionControl) {
			modules.Terminals.ReleaseAll(ctx, user)
		}
	})

	connections := registerConnections(router, deps, setup, modules, auth, logins)
	logins.OnEnd(connections.HasOwner)
	modules.Apps = oauth.New(oauth.NewRepository(deps.DB), connections, oauth.NewDocumentClient(), env.PUBLIC_URL)
	oauth.Register(app, router, modules.Apps, auth, deps.Cache)
	tools := toolDeps(deps, setup, modules, connections)
	tools.Tokens, tools.MetadataURL = modules.Apps, env.PUBLIC_URL+oauth.MetadataPath
	handler := adaptor.HTTPHandler(mcp.New(tools).Handler())
	app.Post("/mcp", handler)
	app.Get("/mcp", handler)
	app.Delete("/mcp", handler)
	return modules
}

// registerConnections builds what AI apps do through MCP, except how they get in.
func registerConnections(router fiber.Router, deps Deps, setup setup, m *Modules, auth *authmw.Auth, owners connection.Owners) *connection.Service {
	connectionRepo := connectionrepo.New(deps.DB)
	connections := connection.New(connectionRepo, owners, m.Servers.Name, m.Audit, m.hub)
	connections.Accounts(m.AI.Name)
	connections.OnRenamed(func(ctx context.Context) { m.Terminals.Refresh(ctx, nil) })
	connections.OnHandover(m.Terminals.Handover)
	connections.OnAsked(func(ctx context.Context, ownerID uuid.UUID, r *connection.AccessRequest) {
		setup.notify(ctx, accessNotification(ownerID, r))
	})
	m.Tasks = task.New(task.Deps{Repo: taskrepo.New(deps.DB), AI: m.AI, Terminals: m.Terminals, Servers: m.Servers, Actions: m.Actions, Connections: connections,
		Emergency: m.Emergency, Audit: m.Audit, Events: m.hub, Notify: func(ctx context.Context, ownerID uuid.UUID, l *task.ListRecord, t *task.Record) {
			setup.notify(ctx, taskNotification(ownerID, l, t))
		}})
	m.AI.Queued(taskrepo.New(deps.DB).Queued)
	m.Emergency.OnStop(m.Tasks)
	connections.OnRevoked(func(ctx context.Context, id uuid.UUID) {
		m.Tasks.ConnectionEnded(ctx, id)
		m.Actions.StopConnection(id)
	})
	m.AI.Chats(connectionRepo.ChatAccounts)

	connectioncontroller.Register(router, connections, auth)
	actioncontroller.Register(router, actionrepo.New(deps.DB), auth)
	taskcontroller.Register(router, m.Tasks, taskrepo.New(deps.DB), auth)
	return connections
}

// toolDeps returns what the MCP tools need, except what knows the apps.
func toolDeps(deps Deps, setup setup, m *Modules, connections *connection.Service) mcp.Deps {
	return mcp.Deps{Files: m.files, Connections: connections, Servers: m.Servers, Terminals: m.Terminals, Sessions: terminalrepo.New(deps.DB).Recent,
		Actions: m.Actions, Approvals: m.Approvals, Emergency: m.Emergency, AI: m.AI, Tasks: m.Tasks, AuditLog: auditrepo.New(deps.DB).OfConnection,
		Name: setup.name, Version: api.Version(), URL: setup.publicURL,
		LoginWanted: func(ctx context.Context, userID, accountID uuid.UUID, what, page string) {
			setup.notify(ctx, pushservice.Notification{UserID: userID, Kind: pushservice.KindAILogin, ID: accountID, Title: "AI meminta login akun", Body: what, Path: page})
		}}
}

// setup is what differs between a Jentera server and the Local workspace of the desktop
// app, next to the logins.
type setup struct {
	name        string
	publicURL   string // empty: servers cannot reach this Jentera
	maxSessions int
	notify      func(ctx context.Context, n pushservice.Notification)
}

// register builds the modules that work the same with and without logins.
func register(router fiber.Router, deps Deps, setup setup, auditLog *audit.Service, auth *authmw.Auth, confirmer authservice.Confirmer) *Modules {
	hub := core.NewEvents()
	servers := server.New(serverrepo.New(deps.DB), deps.Vault, auditLog, hub, deps.Agent, setup.name, setup.publicURL)
	terminalRepo := terminalrepo.New(deps.DB)
	recordings := recording.New(recordingrepo.New(deps.DB), deps.Vault, auditLog)
	terminals := terminal.New(terminalRepo, servers, auditLog, hub, recordings, setup.maxSessions)
	approvalRepo := approvalrepo.New(deps.DB)
	stop := emergency.New(emergencyrepo.New(deps.DB), auditLog, hub)
	actions := action.New(actionrepo.New(deps.DB), servers, auditLog)
	approvals := approval.New(approvalRepo, servers, origins{terminals, actions}, stop, auditLog, hub)
	stop.OnStop(approvals)
	stop.OnStop(terminals)
	stop.OnStop(actions)
	terminals.OnHalted(stop.Changed)
	approvals.OnPending(func(ctx context.Context, request *approval.Approval) {
		body := "Ada command yang menunggu persetujuan di " + request.Server.Name
		if request.Session != nil {
			body += ", sesi " + request.Session.Name
		}
		setup.notify(ctx, pushservice.Notification{Permission: permission.SudoApprove, Kind: pushservice.KindApproval, ID: request.ID,
			Title: "Izin sudo diminta", Body: body, Path: "/izin?id=" + request.ID.String(), ExpiresAt: &request.ExpiresAt})
	})

	agents := ai.New(airepo.New(deps.DB), servers, terminals, auditLog, hub)
	terminals.OnAgents(agents.Agents)
	terminals.OnEnded(agents.SessionEnded)
	agents.OnRun(func(ctx context.Context, r *ai.RunRecord) { notifyRun(ctx, setup, r) })

	servers.OnSudo(approvals.Serve)
	servers.OnDeleted(terminals.ServerDeleted)
	servers.OnLocalControl(terminals.LocalControl)
	servers.OnConnected(agents.Connected)
	servers.OnAgentChanged(agents.Connected)

	serverFiles := files.New(servers, auditLog)
	servercontroller.Register(router, servers, auth)
	filescontroller.Register(router, serverFiles, auth)
	terminalcontroller.Register(deps.Lifetime, router, terminals, terminalRepo, auth)
	approvalcontroller.Register(router, approvals, approvalRepo, auth, confirmer)
	recordingcontroller.Register(router, recordings, terminals, auth)
	settingscontroller.Register(router, approvals, recordings, auth, confirmer)
	emergencycontroller.Register(router, stop, auth)
	aicontroller.Register(router, agents, airepo.New(deps.DB), auth)
	auditcontroller.Register(router, auditrepo.New(deps.DB), auth)
	events.Register(deps.Lifetime, router, hub, auth)

	return &Modules{Audit: auditLog, Servers: servers, Terminals: terminals, Approvals: approvals, Emergency: stop, Recordings: recordings, Actions: actions, AI: agents,
		files: serverFiles, hub: hub}
}

// notifyRun tells who started an agent that it needs them.
func notifyRun(ctx context.Context, setup setup, r *ai.RunRecord) {
	n := pushservice.Notification{UserID: r.StartedByID, ID: r.ID, Body: r.SessionName + " di " + r.ServerName}
	if r.SessionID != nil {
		n.Path = "/sesi/" + r.SessionID.String()
	}
	switch {
	case r.TaskID != nil: // the task tells
		return
	case r.State == ai.LoggedOut:
		n.Kind, n.Title, n.Path = pushservice.KindAILogin, "Akun AI perlu login", "/akun-ai/login?account="+r.AccountID.String()+"&server="+r.ServerID.String()
	case r.State == ai.WaitingInput:
		n.Kind, n.Title = pushservice.KindAgentWaiting, "Agent menunggu jawaban"
	case r.State == ai.Limited:
		n.Kind, n.Title = pushservice.KindAgentWaiting, "Agent kena limit akun"
	case r.State == ai.Idle && r.Turns > 0:
		n.Kind, n.Title = pushservice.KindAgentDone, "Agent selesai"
	case r.State == ai.Failed:
		n.Kind, n.Title = pushservice.KindAgentFailed, "Agent berhenti karena gagal"
	default:
		return
	}
	setup.notify(ctx, n)
}

// taskNotification tells the owner of a list what a task waits for. Without a task the
// whole list is done.
func taskNotification(ownerID uuid.UUID, l *task.ListRecord, t *task.Record) pushservice.Notification {
	n := pushservice.Notification{UserID: ownerID, ID: l.ID, Kind: pushservice.KindAgentDone, Title: "Semua tugas selesai", Body: l.Title, Path: "/tugas"}
	if t == nil {
		return n
	}
	n.ID, n.Body, n.Path = t.ID, t.Title+" di "+t.ServerName, "/tugas/"+t.ID.String()
	switch t.Status {
	case task.WaitingLogin:
		n.Kind, n.Title, n.Path = pushservice.KindAILogin, "Tugas menunggu login akun AI", "/akun-ai/login?account="+t.AccountID.String()+"&server="+t.ServerID.String()
	case task.WaitingInput:
		n.Kind, n.Title = pushservice.KindAgentWaiting, "Tugas menunggu kamu"
	case task.Failed:
		n.Kind, n.Title = pushservice.KindAgentFailed, "Tugas gagal"
	case task.Review:
		n.Title = "Tugas menunggu pemeriksaan"
	}
	return n
}

// accessNotification tells the owner of a connection that an AI asks for more. What the AI
// gives as its reason stays out: it is free text, and a locked screen shows it without
// the rest of the request.
func accessNotification(ownerID uuid.UUID, r *connection.AccessRequest) pushservice.Notification {
	title, body := " meminta akses", ""
	switch {
	case r.Kind == connection.KindHandover && r.Session != nil:
		title, body = " meminta kendali", "Sesi "+brief(r.Session.Name)
	case r.Kind == connection.KindAccount && r.Account != nil && r.Server != nil:
		title, body = " mau memakai profil AI", brief(r.Account.Name)+" di "+brief(r.Server.Name)
		if r.Task != nil {
			body += " untuk tugas " + brief(r.Task.Name)
		}
	case r.Session != nil:
		body = "Sesi " + brief(r.Session.Name)
	case r.Server != nil:
		body = "Server " + brief(r.Server.Name)
	case r.TaskList != nil:
		body = "Daftar tugas " + brief(r.TaskList.Name)
	case r.Folder != nil:
		body = "Folder " + brief(*r.Folder)
	}
	if r.Chat != nil {
		body += ", diminta dari chat " + brief(r.Chat.Name)
	}
	return pushservice.Notification{UserID: ownerID, Permission: permission.MCPManage, Kind: pushservice.KindApproval, ID: r.ID,
		Title: brief(r.Connection.Name) + title, Body: body, Path: "/izin"}
}

// brief is a name that an AI may have chosen, on one line and not too long.
func brief(name string) string {
	runes := []rune(strings.Join(strings.FieldsFunc(name, func(r rune) bool { return r != ' ' && !unicode.IsPrint(r) }), " "))
	if len(runes) > 80 {
		return string(runes[:79]) + "…"
	}
	return string(runes)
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
