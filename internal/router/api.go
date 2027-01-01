package router

import (
	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/action"
	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/core/approval"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/emergency"
	"github.com/alphanusa/public_jentera_be/core/files"
	"github.com/alphanusa/public_jentera_be/core/git"
	"github.com/alphanusa/public_jentera_be/core/mcphub"
	"github.com/alphanusa/public_jentera_be/core/recording"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/core/skill"
	"github.com/alphanusa/public_jentera_be/core/task"
	"github.com/alphanusa/public_jentera_be/core/terminal"
	"github.com/alphanusa/public_jentera_be/core/wake"

	"context"
	"database/sql/driver"
	"errors"
	"time"

	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authservice "github.com/alphanusa/public_jentera_be/internal/modules/auth/service"
	"github.com/alphanusa/public_jentera_be/internal/modules/oauth"
	pushservice "github.com/alphanusa/public_jentera_be/internal/modules/push/service"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/log"
	"gorm.io/gorm"
)

// Deps are the shared resources created once in cmd/api and handed to the modules.
type Deps struct {
	// Lifetime ends when Jentera stops; open WebSockets end with it.
	Lifetime context.Context
	DB       *gorm.DB
	Cache    common.CacheProvider
	Vault    *core.Vault
	Provider *authservice.Provider
	Agent    *server.AgentFiles
}

// Modules are the services whose background work cmd/api starts. The Local workspace has
// no Logins, Push, and Apps.
type Modules struct {
	Audit      *audit.Service
	Logins     *authservice.Service
	Servers    *server.Service
	Terminals  *terminal.Service
	Approvals  *approval.Service
	Emergency  *emergency.Service
	Recordings *recording.Service
	Actions    *action.Service
	AI         *ai.Service
	Push       *pushservice.Service
	Apps       *oauth.Service
	Tasks      *task.Service
	MCPs       *mcphub.Service
	Git        *git.Service
	Skills     *skill.Service
	Wake       *wake.Service

	// Shared with the modules that only a server has.
	files   *files.Service
	hub     *core.Events
	origins *origins
}

// Start starts the work that goes on until lifetime ends, except that of the logins, the
// notifications, and the cleanup of the audit log.
func (m *Modules) Start(lifetime context.Context) error {
	// Before anything that could hand out a permit.
	if err := m.Emergency.Start(lifetime); err != nil {
		return err
	}
	m.Approvals.Start(lifetime)
	if err := m.Recordings.Start(lifetime); err != nil {
		return err
	}
	// The terminals first: they wait for their servers to connect.
	if err := m.Terminals.Start(lifetime); err != nil {
		return err
	}
	if err := m.Actions.Start(lifetime); err != nil {
		return err
	}
	// Ctrl+C may not have reached every session before Jentera stopped.
	if m.Emergency.Check() != nil {
		_ = m.Terminals.Halt(lifetime)
	}
	if err := m.AI.Start(lifetime); err != nil {
		return err
	}
	if err := m.Tasks.Start(lifetime); err != nil {
		return err
	}
	m.MCPs.Start(lifetime)
	m.Wake.Start(lifetime)
	return m.Servers.Start(lifetime)
}

func Init(app *fiber.App, deps Deps) *Modules {
	// Probes for orchestrators such as Kubernetes: /livez answers 200 while the
	// process serves HTTP, /readyz only when the database and the cache answer.
	// /health is the same liveness check under the name the Docker HEALTHCHECK and
	// existing deployments call.
	app.Get("/health", livez)
	app.Get("/livez", livez)
	app.Get("/readyz", readyz(deps))

	// The API reference is for local development only.
	if common.IsDevelopment() {
		registerDocs(app)
	}

	return RouterV1(app, deps)
}

func livez(c fiber.Ctx) error {
	return c.JSON(types.Response{Message: "OK"})
}

// readyTimeout limits each readiness check, so one hung dependency cannot hold the
// probe until the orchestrator gives up on it.
const readyTimeout = 2 * time.Second

// readyz pings the database and the cache (Redis; the memory cache always answers),
// each for at most readyTimeout, and answers 200 when both answer and 503 otherwise.
// The body reports each dependency as "ok" or "unavailable"; the error itself is
// only logged, because it can name hosts, users, and other connection details. The
// login provider and the servers are not checked: Jentera still works for people who
// are logged in.
func readyz(deps Deps) fiber.Handler {
	return func(c fiber.Ctx) error {
		checks := []struct {
			name string
			ping func(context.Context) error
		}{
			{"database", func(ctx context.Context) error {
				sqlDB, err := deps.DB.DB()
				if err != nil {
					return err
				}
				// With every connection in use the database is reachable; a ping would
				// only wait for a connection to come free, so a busy pool would take
				// every replica out of service at once. A dead database shows up in the
				// failing requests, and here as soon as a connection is free again.
				stats := sqlDB.Stats()
				if stats.MaxOpenConnections > 0 && stats.InUse >= stats.MaxOpenConnections {
					return nil
				}
				// An idle connection the database has closed (after a restart, say)
				// fails one ping and is dropped. Ping past those, so the probe reports
				// the database and not the stale connections left in the pool.
				for range stats.Idle {
					if err := sqlDB.PingContext(ctx); !errors.Is(err, driver.ErrBadConn) {
						return err
					}
				}
				return sqlDB.PingContext(ctx)
			}},
			{"cache", deps.Cache.Ping},
		}

		status, message := fiber.StatusOK, "OK"
		states := make(map[string]string, len(checks))
		for _, check := range checks {
			ctx, cancel := context.WithTimeout(c.Context(), readyTimeout)
			err := check.ping(ctx)
			cancel()
			if err != nil {
				log.Warnw("Readiness check failed", "dependency", check.name, "error", err)
				states[check.name] = "unavailable"
				status, message = fiber.StatusServiceUnavailable, "Not ready"
				continue
			}
			states[check.name] = "ok"
		}
		return c.Status(status).JSON(types.Response{
			Message: message,
			Data:    states,
		})
	}
}
