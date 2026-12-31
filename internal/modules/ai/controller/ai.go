package controller

import (
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	"github.com/alphanusa/public_jentera_be/internal/modules/ai/repository"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
)

type createAccount struct {
	Provider    string      `json:"provider" validate:"required,oneof=codex claude"`
	Label       string      `json:"label" validate:"required,max=50"`
	Email       string      `json:"email" validate:"omitempty,email,max=254"`
	Kind        string      `json:"kind" validate:"omitempty,oneof=subscription team api_key"`
	Note        string      `json:"note" validate:"max=500"`
	AskFirst    bool        `json:"ask_first"`
	MaxSessions int         `json:"max_sessions" validate:"omitempty,min=1,max=20"`
	ServerIDs   []uuid.UUID `json:"server_ids" validate:"max=1000"`
}

type model struct {
	ID      string   `json:"id" validate:"required,max=100,aimodel"`
	Efforts []string `json:"efforts" validate:"max=20,dive,max=30"`
}

type patchAccount struct {
	Label        *string              `json:"label" validate:"omitempty,max=50"`
	Email        *string              `json:"email" validate:"omitempty,email,max=254"`
	Note         *string              `json:"note" validate:"omitempty,max=500"`
	AskFirst     *bool                `json:"ask_first"`
	MaxSessions  *int                 `json:"max_sessions" validate:"omitempty,min=1,max=20"`
	ServerIDs    *[]uuid.UUID         `json:"server_ids" validate:"omitempty,max=1000"`
	Models       *[]model             `json:"models" validate:"omitempty,max=100,dive"`
	DefaultModel types.Field[*string] `json:"default_model"`
}

type onServer struct {
	ServerID uuid.UUID `json:"server_id" validate:"required"`
	Restart  bool      `json:"restart"`
}

type key struct {
	Key       string      `json:"key" validate:"required,min=20,max=500,printascii"`
	ServerIDs []uuid.UUID `json:"server_ids" validate:"required,min=1,max=1000"`
}

type onServers struct {
	ServerIDs []uuid.UUID `json:"server_ids" validate:"required,min=1,max=1000"`
}

type code struct {
	Code string `json:"code" validate:"required,max=2000"`
}

type priority struct {
	AccountIDs []uuid.UUID `json:"account_ids" validate:"max=1000"`
}

type install struct {
	Provider string `json:"provider" validate:"required,oneof=codex claude"`
}

type listRuns struct {
	types.PaginationQuery
	AccountID uuid.UUID `query:"account_id"`
	ServerID  uuid.UUID `query:"server_id"`
	Active    *bool     `query:"active"`
}

type startRun struct {
	ServerID         uuid.UUID `json:"server_id" validate:"required"`
	AccountID        uuid.UUID `json:"account_id" validate:"required"`
	Model            *string   `json:"model" validate:"omitempty,max=100,aimodel"`
	Effort           *string   `json:"effort" validate:"omitempty,max=30,alphanum"`
	Name             string    `json:"name" validate:"max=100"`
	WorkingDirectory string    `json:"working_directory" validate:"required,max=4096"`
	Prompt           string    `json:"prompt" validate:"max=100000"`
	Cols             int       `json:"cols" validate:"omitempty,min=2,max=500"`
	Rows             int       `json:"rows" validate:"omitempty,min=1,max=200"`
}

func viewer(c fiber.Ctx) ai.Viewer {
	id := authmw.Identity(c)
	return ai.Viewer{ID: id.User.ID, Permissions: id.Permissions}
}

func value(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Register registers the routes of the AI accounts and the agents that use them.
func Register(api fiber.Router, svc *ai.Service, repo *repository.Repository, auth *authmw.Auth) {
	read, control := auth.Require(permission.SessionRead), auth.Require(permission.SessionControl)

	api.Get("/ai/accounts", read, func(c fiber.Ctx) error {
		accounts, err := svc.List(c.Context(), viewer(c))
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Daftar akun AI", Data: accounts})
	})
	api.Post("/ai/accounts", auth.Login(), func(c fiber.Ctx) error {
		var body createAccount
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		account, err := svc.Create(c.Context(), viewer(c), ai.AccountInput{Provider: body.Provider, Label: body.Label, Email: body.Email, Kind: body.Kind, Note: body.Note, AskFirst: body.AskFirst, MaxSessions: body.MaxSessions, ServerIDs: body.ServerIDs})
		if err != nil {
			return err
		}
		return c.Status(fiber.StatusCreated).JSON(types.Response{Message: "Akun AI ditambahkan", Data: account})
	})
	api.Get("/ai/accounts/:id", read, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		account, err := svc.Get(c.Context(), viewer(c), p.Id)
		return "Detail akun AI", account, err
	}))
	api.Patch("/ai/accounts/:id", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body patchAccount
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		change := ai.AccountChange{Label: body.Label, Email: body.Email, Note: body.Note, AskFirst: body.AskFirst, MaxSessions: body.MaxSessions, ServerIDs: body.ServerIDs, DefaultModel: body.DefaultModel.Pointer()}
		if body.Models != nil {
			models := make([]ai.Model, len(*body.Models))
			for i, m := range *body.Models {
				models[i] = ai.Model(m)
			}
			change.Models = &models
		}
		account, err := svc.Update(c.Context(), viewer(c), p.Id, change)
		return "Akun AI diubah", account, err
	}))
	api.Delete("/ai/accounts/:id", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		return "Akun AI dihapus dari Jentera", nil, svc.Delete(c.Context(), viewer(c), p.Id)
	}))
	api.Get("/ai/accounts/:id/models", read, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		models, at, err := svc.Models(c.Context(), p.Id, fiber.Query[bool](c, "refresh"))
		return "Model akun AI", fiber.Map{"models": models, "fetched_at": at}, err
	}))
	api.Post("/ai/accounts/:id/check", read, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		account, err := svc.Check(c.Context(), viewer(c), p.Id)
		return "Status login dicek", account, err
	}))
	api.Post("/ai/accounts/:id/login", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body onServer
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		login, err := svc.StartLogin(c.Context(), viewer(c), p.Id, body.ServerID, body.Restart)
		return "Login dimulai", login, err
	}))
	api.Post("/ai/accounts/:id/logout", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body onServer
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		account, err := svc.Logout(c.Context(), viewer(c), p.Id, body.ServerID)
		return "Akun AI dikeluarkan dari server", account, err
	}))
	api.Put("/ai/accounts/:id/key", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body key
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		results, err := svc.InstallKey(c.Context(), viewer(c), p.Id, body.Key, body.ServerIDs)
		return "Hasil pemasangan API key", results, err
	}))
	api.Delete("/ai/accounts/:id/key", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body onServers
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		results, err := svc.RemoveKey(c.Context(), viewer(c), p.Id, body.ServerIDs)
		return "Hasil penghapusan API key", results, err
	}))

	api.Get("/ai/logins/:id", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		login, err := svc.LoginOf(viewer(c), p.Id)
		return "Keadaan login", login, err
	}))
	api.Delete("/ai/logins/:id", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		return "Login dibatalkan", nil, svc.CancelLogin(viewer(c), p.Id)
	}))
	api.Post("/ai/logins/:id/code", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body code
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		login, err := svc.SendCode(viewer(c), p.Id, body.Code)
		return "Kode dikirim", login, err
	}))

	api.Get("/servers/:id/ai", auth.Require(permission.ServerRead), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		server, err := svc.Server(c.Context(), viewer(c), p.Id)
		return "Akun AI di server", server, err
	}))
	api.Put("/servers/:id/ai", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body priority
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		server, err := svc.SetServer(c.Context(), viewer(c), p.Id, body.AccountIDs)
		return "Akun AI di server diubah", server, err
	}))
	api.Post("/servers/:id/ai/install", control, auth.Require(permission.ServerWrite), func(c fiber.Ctx) error {
		var param types.ParamId
		var body install
		if err := c.Bind().URI(&param); err != nil {
			return err
		}
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		session, err := svc.InstallCLI(c.Context(), param.Id, body.Provider)
		if err != nil {
			return err
		}
		return c.Status(fiber.StatusCreated).JSON(types.Response{Message: "Installer dijalankan", Data: session})
	})

	api.Get("/ai/runs", read, func(c fiber.Ctx) error {
		var query listRuns
		if err := c.Bind().Query(&query); err != nil {
			return err
		}
		page, err := repo.Page(c.Context(), ai.RunFilter{AccountID: query.AccountID, ServerID: query.ServerID, Active: query.Active}, &query.PaginationQuery)
		if err != nil {
			return err
		}
		runs := make([]*ai.Run, len(page.Items))
		for i := range page.Items {
			runs[i] = ai.ViewRun(&page.Items[i])
		}
		return c.JSON(types.Response{Message: "Sesi agent AI", Data: runs, Meta: page.Meta})
	})
	api.Post("/ai/runs", control, func(c fiber.Ctx) error {
		var body startRun
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		session, err := svc.Run(c.Context(), viewer(c), ai.StartInput{ServerID: body.ServerID, AccountID: body.AccountID, Model: value(body.Model), Effort: value(body.Effort),
			Name: body.Name, Folder: body.WorkingDirectory, Prompt: body.Prompt, Cols: body.Cols, Rows: body.Rows})
		if err != nil {
			return err
		}
		return c.Status(fiber.StatusCreated).JSON(types.Response{Message: "Agent dimulai", Data: session})
	})
}
