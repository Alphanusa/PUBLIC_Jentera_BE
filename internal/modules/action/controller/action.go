package controller

import (
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core/action"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	"github.com/alphanusa/public_jentera_be/internal/modules/action/repository"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
)

type listQuery struct {
	types.PaginationQuery
	SessionID uuid.UUID `query:"session_id"`
	ChatID    uuid.UUID `query:"chat_id"`
	ServerID  uuid.UUID `query:"server_id"`
}

// Register registers the log of what AI did.
func Register(api fiber.Router, repo *repository.Repository, auth *authmw.Auth) {
	api.Get("/ai-actions", auth.Require(permission.SessionRead), func(c fiber.Ctx) error {
		var query listQuery
		if err := c.Bind().Query(&query); err != nil {
			return err
		}
		page, err := repo.Page(c.Context(), action.Filter{SessionID: query.SessionID, ChatID: query.ChatID, ServerID: query.ServerID}, &query.PaginationQuery)
		if err != nil {
			return err
		}
		actions := make([]*action.Action, len(page.Items))
		for i := range page.Items {
			actions[i] = action.View(&page.Items[i])
		}
		return c.JSON(types.Response{Message: "Langkah AI", Data: actions, Meta: page.Meta})
	})
}
