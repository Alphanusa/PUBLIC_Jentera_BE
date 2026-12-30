package controller

import (
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	"github.com/alphanusa/public_jentera_be/internal/modules/audit/repository"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

// LogQuery is the query of GET /v1/audit: the pagination and created_at range of
// every list, and filters that each match exactly.
type LogQuery struct {
	types.PaginationQuery
	ActorID   uuid.UUID `query:"actor_id"`
	ServerID  uuid.UUID `query:"server_id"`
	SessionID uuid.UUID `query:"session_id"`
	Action    string    `query:"action"`
	Outcome   string    `query:"outcome"`
}

// Register registers the audit routes.
func Register(api fiber.Router, repo *repository.Repository, auth *authmw.Auth) {
	api.Get("/audit", auth.Require(permission.SessionRead), func(c fiber.Ctx) error {
		var query LogQuery
		if err := c.Bind().Query(&query); err != nil {
			return err
		}
		filter := audit.Filter{
			ActorID: query.ActorID, ServerID: query.ServerID, SessionID: query.SessionID,
			Action: query.Action, Outcome: query.Outcome,
		}
		page, err := repo.Page(c.Context(), filter, &query.PaginationQuery)
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Catatan audit", Data: page.Items, Meta: page.Meta})
	})
}
