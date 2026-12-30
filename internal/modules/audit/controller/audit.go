package controller

import (
	"template/internal/common"
	"template/internal/common/permission"
	"template/internal/common/types"
	auditrepo "template/internal/modules/audit/repository"
	"template/internal/modules/audit/service"
	authmw "template/internal/modules/auth/middleware"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

// Nodes are the permission nodes this module checks; the router adds them to the
// catalog. The admin group holds "*", so it has them.
var Nodes = []permission.Node{
	{Name: "audit.log.read", Description: "Read the security audit log"},
}

// LogQuery is the query of GET /v1/audit/logs: the pagination and created_at range
// of every list, and filters that each match exactly.
type LogQuery struct {
	types.PaginationQuery
	ActorID  uuid.UUID `query:"actor_id"`
	TargetID uuid.UUID `query:"target_id"`
	Action   string    `query:"action"`
}

// Register registers the audit routes. Reading the log changes nothing, so it
// needs no sudo.
func Register(api fiber.Router, svc *service.Service, auth *authmw.Auth) {
	router := api.Group("/audit")

	router.Get("/logs", auth.Authenticate(), auth.Require("audit.log.read"), func(c fiber.Ctx) error {
		var query LogQuery
		if err := c.Bind().Query(&query); err != nil {
			return err
		}

		filter := auditrepo.Filter{ActorID: query.ActorID, TargetID: query.TargetID, Action: query.Action}
		page, err := common.Paginate[auditrepo.Log](c.Context(), svc.ListQuery(filter), &query.PaginationQuery)
		if err != nil {
			return common.PageError(c, err)
		}
		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Get audit logs success",
			Data:    page.Items,
			Meta:    page.Meta,
		})
	})
}
