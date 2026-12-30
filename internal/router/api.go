package router

import (
	"context"
	"database/sql/driver"
	"errors"
	"time"

	"template/internal/common"
	"template/internal/common/types"
	auditservice "template/internal/modules/audit/service"
	authservice "template/internal/modules/auth/service"
	uploadsservice "template/internal/modules/uploads/service"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/log"
	"gorm.io/gorm"
)

// Deps are the shared resources created once in cmd/api and handed to the modules.
type Deps struct {
	DB         *gorm.DB
	Cache      common.CacheProvider
	S3         *common.S3 // nil when uploads are disabled
	Centrifugo *common.Centrifugo
	Mailer     common.Mailer
}

// Modules exposes the services cmd/api needs after wiring, such as the uploads,
// auth, and audit services whose cleanup jobs run in the background.
type Modules struct {
	Uploads *uploadsservice.Service
	Auth    *authservice.Service
	Audit   *auditservice.Service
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
// only logged, because it can name hosts, users, and other connection details. S3
// and Centrifugo are not checked: without them only uploads or realtime fail, and
// taking every replica out of service would make the rest of the API fail too.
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
