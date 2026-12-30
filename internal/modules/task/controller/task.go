package controller

import (
	"context"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/task"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
	"github.com/alphanusa/public_jentera_be/internal/modules/task/repository"
)

type listQuery struct {
	types.PaginationQuery
	Active    *bool     `query:"active"`
	ProjectID uuid.UUID `query:"project_id"`
	ChatID    uuid.UUID `query:"chat_id"`
}

type patchList struct {
	Order       []uuid.UUID `json:"order" validate:"max=50"`
	MaxParallel *int        `json:"max_parallel" validate:"omitempty,min=1,max=10"`
}

type review struct {
	Passed *bool  `json:"passed" validate:"required"`
	Note   string `json:"note" validate:"max=5000"`
}

type retry struct {
	AccountID *uuid.UUID           `json:"account_id"`
	Model     *string              `json:"model" validate:"omitempty,max=100,aimodel"`
	Effort    types.Field[*string] `json:"effort"`
	Note      string               `json:"note" validate:"max=5000"`
}

// Register registers the routes of the tasks. AI makes them over MCP; people look and steer.
func Register(api fiber.Router, svc *task.Service, repo *repository.Repository, auth *authmw.Auth) {
	read, control := auth.Require(permission.SessionRead), auth.Require(permission.SessionControl)

	api.Get("/task-lists", read, func(c fiber.Ctx) error {
		var query listQuery
		if err := c.Bind().Query(&query); err != nil {
			return err
		}
		page, err := repo.Page(c.Context(), task.Filter{Active: query.Active, ProjectID: query.ProjectID, ChatID: query.ChatID}, &query.PaginationQuery)
		if err != nil {
			return err
		}
		lists, err := svc.Views(c.Context(), page.Items)
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Daftar tugas", Data: lists, Meta: page.Meta})
	})
	api.Get("/task-lists/:id", read, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		list, err := svc.List(c.Context(), p.Id)
		return "Daftar tugas", list, err
	}))
	api.Patch("/task-lists/:id", control, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body patchList
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		list, err := svc.Change(c.Context(), p.Id, body.Order, body.MaxParallel)
		return "Daftar tugas diubah", list, err
	}))
	for name, does := range map[string]struct {
		message string
		do      func(ctx context.Context, id uuid.UUID) (*task.List, error)
	}{
		"pause":  {"Daftar tugas dijeda", svc.Pause},
		"resume": {"Daftar tugas dilanjutkan", svc.Resume},
		"cancel": {"Daftar tugas dibatalkan", func(ctx context.Context, id uuid.UUID) (*task.List, error) { return svc.Cancel(ctx, id, nil) }},
	} {
		api.Post("/task-lists/:id/"+name, control, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
			list, err := does.do(c.Context(), p.Id)
			return does.message, list, err
		}))
	}

	api.Get("/tasks/:id", read, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		t, _, err := svc.Task(c.Context(), p.Id)
		return "Detail tugas", t, err
	}))
	api.Post("/tasks/:id/review", control, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body review
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		t, err := svc.Update(c.Context(), p.Id, task.Update{Passed: body.Passed, Note: body.Note})
		return "Hasil pemeriksaan disimpan", t, err
	}))
	api.Post("/tasks/:id/retry", control, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body retry
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		id := authmw.Identity(c)
		again := task.Again{AccountID: body.AccountID, Model: body.Model, Note: body.Note, By: &ai.Viewer{ID: id.User.ID, Permissions: id.Permissions}}
		if effort := body.Effort.Pointer(); effort != nil {
			none := ""
			if again.Effort = &none; *effort != nil {
				again.Effort = *effort
			}
		}
		t, err := svc.Retry(c.Context(), p.Id, again)
		return "Tugas diulangi", t, err
	}))
	api.Post("/tasks/:id/cancel", control, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		t, err := svc.CancelTask(c.Context(), p.Id)
		return "Tugas dibatalkan", t, err
	}))
}
