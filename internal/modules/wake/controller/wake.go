// Package controller shows people what became of the notices for chats.
package controller

import (
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
	connectioncontroller "github.com/alphanusa/public_jentera_be/internal/modules/connection/controller"
	"github.com/alphanusa/public_jentera_be/internal/modules/wake/repository"
)

// What a notice can be for people.
const (
	waiting = "waiting" // for the chat to ask for it
	taken   = "taken"
	over    = "over" // before the chat asked for it
)

type event struct {
	Event     string    `json:"event"`
	Detail    string    `json:"detail"`
	CreatedAt time.Time `json:"created_at"`
}

type notice struct {
	ID        uuid.UUID  `json:"id"`
	Chat      core.Ref   `json:"chat"`
	About     string     `json:"about"`
	ObjectID  uuid.UUID  `json:"object_id"`
	Title     string     `json:"title"`
	Status    string     `json:"status"`
	State     string     `json:"state"`
	CreatedAt time.Time  `json:"created_at"`
	TakenAt   *time.Time `json:"taken_at"`
	History   []event    `json:"history"`
}

func view(r *repository.Row) *notice {
	v := &notice{ID: r.ID, Chat: core.Ref{ID: r.ChatID, Name: r.ChatLabel}, About: r.About, ObjectID: r.ObjectID, Title: r.Title, Status: r.Status, State: waiting,
		CreatedAt: r.CreatedAt, TakenAt: r.SeenAt, History: []event{}}
	switch {
	case r.SeenBy != nil:
		v.State = taken
	case r.ReplacedAt != nil:
		v.State = over
	}
	return v
}

// Register registers the route of the notices of a connection.
func Register(api fiber.Router, repo *repository.Repository, connections *connection.Service, auth *authmw.Auth) {
	api.Get("/connections/:id/notices", auth.Require(permission.MCPManage), func(c fiber.Ctx) error {
		var query types.PaginationQuery
		if err := c.Bind().Query(&query); err != nil {
			return err
		}
		var path types.ParamId
		if err := c.Bind().URI(&path); err != nil {
			return err
		}
		if _, err := connections.Get(c.Context(), connectioncontroller.Viewer(c), path.Id); err != nil {
			return err
		}
		page, err := repo.Page(c.Context(), path.Id, &query)
		if err != nil {
			return err
		}
		ids, views, byID := make([]uuid.UUID, len(page.Items)), make([]*notice, len(page.Items)), map[uuid.UUID]*notice{}
		for i := range page.Items {
			ids[i], views[i] = page.Items[i].ID, view(&page.Items[i])
			byID[ids[i]] = views[i]
		}
		history, err := repo.History(c.Context(), ids)
		if err != nil {
			return err
		}
		for _, e := range history {
			v := byID[e.NoticeID]
			v.History = append(v.History, event{e.Event, e.Detail, e.CreatedAt})
		}
		return c.JSON(types.Response{Message: "Kabar untuk chat", Data: views, Meta: page.Meta})
	})
}
