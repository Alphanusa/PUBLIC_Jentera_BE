package controller

import (
	"github.com/gofiber/fiber/v3"

	"github.com/alphanusa/public_jentera_be/core/mcphub"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
	connectioncontroller "github.com/alphanusa/public_jentera_be/internal/modules/connection/controller"
)

type postMCP struct {
	Name         string  `json:"name" validate:"required,max=100"`
	URL          string  `json:"url" validate:"required,max=2000"`
	Note         string  `json:"note" validate:"max=1000"`
	Header       *string `json:"header" validate:"omitempty,max=100"`
	Key          *string `json:"key" validate:"omitempty,max=8000"`
	ClientID     *string `json:"client_id" validate:"omitempty,max=500"`
	ClientSecret *string `json:"client_secret" validate:"omitempty,max=2000"`
}

type patchMCP struct {
	Name          *string           `json:"name" validate:"omitempty,min=1,max=100"`
	URL           *string           `json:"url" validate:"omitempty,max=2000"`
	Note          *string           `json:"note" validate:"omitempty,max=1000"`
	Header        *string           `json:"header" validate:"omitempty,max=100"`
	Key           *string           `json:"key" validate:"omitempty,max=8000"`
	ClientID      *string           `json:"client_id" validate:"omitempty,max=500"`
	ClientSecret  *string           `json:"client_secret" validate:"omitempty,max=2000"`
	Changing      *string           `json:"changing" validate:"omitempty,oneof=allow ask off"`
	Rules         map[string]string `json:"rules" validate:"max=1000,dive,keys,max=200,endkeys,omitempty,oneof=allow ask off"`
	CallLimit     types.Field[*int] `json:"call_limit" validate:"omitempty"`
	RestorePoints *bool             `json:"restore_points"`
}

type postLogin struct {
	State string `json:"state" validate:"required,max=1000"`
	Code  string `json:"code" validate:"max=10000"`
	Iss   string `json:"iss" validate:"max=2000"`
}

// Register registers the routes of the MCP servers that people add. What AI does with
// them comes through MCP.
func Register(api fiber.Router, svc *mcphub.Service, auth *authmw.Auth) {
	manage, viewer := auth.Require(permission.MCPManage), connectioncontroller.Viewer

	api.Get("/mcps", manage, func(c fiber.Ctx) error {
		list, err := svc.List(c.Context(), viewer(c))
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Daftar MCP", Data: list})
	})
	api.Post("/mcps", manage, func(c fiber.Ctx) error {
		var body postMCP
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		server, err := svc.Create(c.Context(), mcphub.Input{Name: &body.Name, URL: &body.URL, Note: &body.Note, Header: body.Header, Key: body.Key, ClientID: body.ClientID, ClientSecret: body.ClientSecret})
		if err != nil {
			return err
		}
		return c.Status(fiber.StatusCreated).JSON(types.Response{Message: "MCP ditambahkan", Data: server})
	})
	// The end of a login, which the page that the browser came back to hands on.
	api.Post("/mcps/login", manage, func(c fiber.Ctx) error {
		var body postLogin
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		server, err := svc.FinishLogin(c.Context(), body.State, body.Code, body.Iss)
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Login MCP selesai", Data: server})
	})
	api.Get("/mcps/:id", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		server, err := svc.Get(c.Context(), viewer(c), p.Id)
		return "Detail MCP", server, err
	}))
	api.Patch("/mcps/:id", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body patchMCP
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		limit := body.CallLimit.Pointer()
		if limit != nil && *limit != nil && (**limit < 1 || **limit > 1_000_000) {
			return "", nil, fiber.NewError(fiber.StatusBadRequest, "Batas panggilan harus 1 sampai 1.000.000")
		}
		server, err := svc.Update(c.Context(), viewer(c), p.Id, mcphub.Input{Name: body.Name, URL: body.URL, Note: body.Note, Header: body.Header, Key: body.Key,
			ClientID: body.ClientID, ClientSecret: body.ClientSecret, Changing: body.Changing, Rules: body.Rules, CallLimit: limit, RestorePoints: body.RestorePoints})
		return "MCP diubah", server, err
	}))
	api.Delete("/mcps/:id", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		return "MCP dihapus", nil, svc.Delete(c.Context(), viewer(c), p.Id)
	}))
	api.Post("/mcps/:id/check", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		server, err := svc.Check(c.Context(), viewer(c), p.Id)
		return "MCP diperiksa", server, err
	}))
	api.Post("/mcps/:id/login", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		address, err := svc.StartLogin(c.Context(), viewer(c), p.Id)
		return "Alamat login MCP", fiber.Map{"url": address}, err
	}))
}
