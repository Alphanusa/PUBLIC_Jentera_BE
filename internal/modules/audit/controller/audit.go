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

	ActivityID uuid.UUID `query:"activity_id"`
	StepID     uuid.UUID `query:"step_id"`
	MCPID      uuid.UUID `query:"mcp_id"`
	Notable    bool      `query:"notable"`
	NoStep     bool      `query:"no_step"`
}

// ActivityQuery is the query of GET /v1/activities.
type ActivityQuery struct {
	types.PaginationQuery
	ConnectionID uuid.UUID `query:"connection_id"`
	ChatID       uuid.UUID `query:"chat_id"`
	ParentID     uuid.UUID `query:"parent_id"`
	SessionID    uuid.UUID `query:"session_id"`
	TaskID       uuid.UUID `query:"task_id"`
	TopLevel     bool      `query:"top_level"`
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
			ActivityID: query.ActivityID, StepID: query.StepID, MCPID: query.MCPID, Notable: query.Notable, NoStep: query.NoStep,
		}
		page, err := repo.Page(c.Context(), filter, &query.PaginationQuery)
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Catatan audit", Data: page.Items, Meta: page.Meta})
	})
	api.Get("/activities", auth.Require(permission.SessionRead), func(c fiber.Ctx) error {
		var query ActivityQuery
		if err := c.Bind().Query(&query); err != nil {
			return err
		}
		filter := audit.ActivityFilter{ConnectionID: query.ConnectionID, ChatID: query.ChatID, ParentID: query.ParentID, SessionID: query.SessionID, TaskID: query.TaskID, TopLevel: query.TopLevel}
		page, err := repo.ActivityPage(c.Context(), filter, &query.PaginationQuery)
		if err != nil {
			return err
		}
		ids := make([]uuid.UUID, len(page.Items))
		for i := range page.Items {
			ids[i] = page.Items[i].ID
		}
		counts, err := repo.Counts(c.Context(), ids)
		if err != nil {
			return err
		}
		views := make([]*audit.Activity, len(page.Items))
		for i := range page.Items {
			views[i] = audit.ViewActivity(&page.Items[i], counts)
		}
		return c.JSON(types.Response{Message: "Kegiatan AI", Data: views, Meta: page.Meta})
	})
	api.Get("/activities/:id", auth.Require(permission.SessionRead), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		row, err := repo.Activity(c.Context(), p.Id)
		if err != nil {
			return "", nil, err
		}
		counts, err := repo.Counts(c.Context(), []uuid.UUID{p.Id})
		if err != nil {
			return "", nil, err
		}
		steps, err := repo.Steps(c.Context(), p.Id)
		if err != nil {
			return "", nil, err
		}
		view := audit.ViewActivity(row, counts)
		view.Steps = audit.ViewSteps(steps, counts)
		return "Kegiatan AI", view, nil
	}))
}
