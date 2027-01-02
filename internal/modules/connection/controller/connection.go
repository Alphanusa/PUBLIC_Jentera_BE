package controller

import (
	"context"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
)

// AccessInput is what a user gives a connection.
type AccessInput struct {
	AllServers   bool        `json:"all_servers"`
	ServerIDs    []uuid.UUID `json:"server_ids" validate:"max=1000"`
	Folders      []string    `json:"folders" validate:"max=20,dive,max=4096"`
	Capabilities []string    `json:"capabilities" validate:"dive,oneof=terminal files agent"`
	AllAccounts  *bool       `json:"all_accounts"`
	AccountIDs   []uuid.UUID `json:"account_ids" validate:"max=1000"`
	AllMCPs      bool        `json:"all_mcps"`
	MCPIDs       []uuid.UUID `json:"mcp_ids" validate:"max=1000"`
	AllRepos     bool        `json:"all_repos"`
	Repos        []string    `json:"repos" validate:"max=3000,dive,max=141"`
}

// Access returns the input with its defaults.
func (in AccessInput) Access() connection.Access {
	return connection.Access{AllServers: in.AllServers, ServerIDs: in.ServerIDs, Folders: in.Folders, Capabilities: in.Capabilities,
		AllAccounts: in.AllAccounts == nil || *in.AllAccounts, AccountIDs: in.AccountIDs, AllMCPs: in.AllMCPs, MCPIDs: in.MCPIDs, AllRepos: in.AllRepos, Repos: in.Repos}
}

type patchConnection struct {
	Label         *string                 `json:"label" validate:"omitempty,min=1,max=100"`
	Access        *AccessInput            `json:"access"`
	ChatAccountID types.Field[*uuid.UUID] `json:"chat_account_id"`
}

type postApproveAccess struct {
	ForChat bool `json:"for_chat"`
}

type patchProject struct {
	Name       *string                 `json:"name" validate:"omitempty,min=1,max=100"`
	References *[]connection.Reference `json:"references"`
}

type patchChat struct {
	Label     *string                 `json:"label" validate:"omitempty,min=1,max=200"`
	ProjectID types.Field[*uuid.UUID] `json:"project_id"`
}

// Viewer returns whose connections the logged-in user may see.
func Viewer(c fiber.Ctx) connection.Viewer {
	id := authmw.Identity(c)
	return connection.Viewer{ID: id.User.ID, Admin: id.Permissions.Has(permission.Admin)}
}

// Register registers the routes of connections, their requests for access, and the
// chats and projects they report.
func Register(api fiber.Router, svc *connection.Service, auth *authmw.Auth) {
	manage, read, control := auth.Require(permission.MCPManage), auth.Require(permission.SessionRead), auth.Require(permission.SessionControl)

	api.Get("/connections", manage, func(c fiber.Ctx) error {
		list, err := svc.List(c.Context(), Viewer(c))
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Daftar koneksi", Data: list})
	})
	api.Get("/connections/:id", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		connection, err := svc.Get(c.Context(), Viewer(c), p.Id)
		return "Detail koneksi", connection, err
	}))
	api.Patch("/connections/:id", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body patchConnection
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		change := connection.Change{Label: body.Label, ChatAccountID: body.ChatAccountID.Pointer()}
		if body.Access != nil {
			access := body.Access.Access()
			change.Access = &access
		}
		connection, err := svc.Update(c.Context(), Viewer(c), p.Id, change)
		return "Koneksi diubah", connection, err
	}))
	api.Delete("/connections/:id", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		n, err := svc.Revoke(c.Context(), Viewer(c), p.Id)
		return "Koneksi diputus", fiber.Map{"active_sessions": n}, err
	}))

	api.Get("/access-requests", manage, func(c fiber.Ctx) error {
		list, err := svc.AccessRequests(c.Context(), Viewer(c))
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Permintaan akses", Data: list})
	})
	api.Post("/access-requests/:id/approve", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body postApproveAccess
		if len(c.Body()) > 0 { // it is optional
			if err := c.Bind().Body(&body); err != nil {
				return "", nil, err
			}
		}
		request, err := svc.Decide(c.Context(), Viewer(c), p.Id, true, body.ForChat)
		return "Akses diberikan", request, err
	}))
	api.Post("/access-requests/:id/deny", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		request, err := svc.Decide(c.Context(), Viewer(c), p.Id, false, false)
		return "Permintaan ditolak", request, err
	}))

	api.Get("/projects", read, func(c fiber.Ctx) error {
		list, err := svc.Projects(c.Context())
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Daftar project", Data: list})
	})
	api.Get("/projects/:id", read, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		project, err := svc.Project(c.Context(), p.Id)
		return "Detail project", project, err
	}))
	api.Patch("/projects/:id", control, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body patchProject
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		project, err := svc.UpdateProject(c.Context(), p.Id, connection.ProjectChange{Name: body.Name, References: body.References})
		return "Project diubah", project, err
	}))
	api.Patch("/chats/:id", control, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body patchChat
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		chat, err := svc.UpdateChat(c.Context(), p.Id, connection.ChatChange{Label: body.Label, ProjectID: body.ProjectID.Pointer()})
		return "Chat diubah", chat, err
	}))
}

// Requests are the apps that want to connect. Approve and Deny return where the browser
// goes next.
type Requests interface {
	Request(ctx context.Context, user, id uuid.UUID) (*connection.Request, error)
	Approve(ctx context.Context, id uuid.UUID, existing *uuid.UUID, label string, access connection.Access) (string, error)
	Deny(ctx context.Context, id uuid.UUID) (string, error)
}

type postApprove struct {
	ConnectionID *uuid.UUID  `json:"connection_id"`
	Label        string      `json:"label" validate:"max=100"`
	Access       AccessInput `json:"access"`
}

// RegisterRequests registers the routes with which a user answers an app.
func RegisterRequests(api fiber.Router, svc Requests, auth *authmw.Auth) {
	manage := auth.Require(permission.MCPManage)
	api.Get("/connection-requests/:id", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		request, err := svc.Request(c.Context(), authmw.Identity(c).User.ID, p.Id)
		return "Aplikasi yang meminta tersambung", request, err
	}))
	api.Post("/connection-requests/:id/approve", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body postApprove
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		address, err := svc.Approve(c.Context(), p.Id, body.ConnectionID, body.Label, body.Access.Access())
		return "Aplikasi diizinkan", fiber.Map{"redirect_url": address}, err
	}))
	api.Post("/connection-requests/:id/deny", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		address, err := svc.Deny(c.Context(), p.Id)
		return "Aplikasi ditolak", fiber.Map{"redirect_url": address}, err
	}))
}
