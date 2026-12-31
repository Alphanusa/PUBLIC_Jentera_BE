package controller

import (
	"strings"

	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"

	"github.com/gofiber/fiber/v3"
)

type postServer struct {
	Name        string   `json:"name" validate:"required,max=100"`
	Host        string   `json:"host" validate:"required_without=PublicKey,omitempty,max=253,hostname_rfc1123|ip"`
	Port        int      `json:"port" validate:"omitempty,min=1,max=65535"`
	Username    string   `json:"username" validate:"omitempty,osuser,ne=root"`
	Environment string   `json:"environment" validate:"omitempty,oneof=development staging production"`
	Tags        []string `json:"tags" validate:"max=20,dive,required,max=50"`
	Description string   `json:"description" validate:"max=2000"`
	Platform    string   `json:"platform" validate:"omitempty,oneof=linux windows"`
	PublicKey   string   `json:"public_key" validate:"required_if=Platform windows,max=1000"`
}

type putAgentKey struct {
	PublicKey string `json:"public_key" validate:"required,max=1000"`
}

type patchServer struct {
	Name        *string   `json:"name" validate:"omitnil,min=1,max=100"`
	Host        *string   `json:"host" validate:"omitnil,max=253,hostname_rfc1123|ip"`
	Port        *int      `json:"port" validate:"omitnil,min=1,max=65535"`
	Environment *string   `json:"environment" validate:"omitnil,oneof=development staging production"`
	Tags        *[]string `json:"tags" validate:"omitnil,max=20,dive,required,max=50"`
	Description *string   `json:"description" validate:"omitnil,max=2000"`
	// ProjectFolder "" goes back to the default.
	ProjectFolder *string `json:"project_folder" validate:"omitnil,max=4096"`
	Enabled       *bool   `json:"enabled"`
}

type postConnect struct {
	Fingerprint string `json:"fingerprint" validate:"required,startswith=SHA256:,max=100"`
}

// RegisterInstall registers the two public routes that the install command uses. They
// are outside /v1 to keep the command short.
func RegisterInstall(app fiber.Router, svc *server.Service) {
	app.Get("/s/:token", func(c fiber.Ctx) error {
		// Fiber answers HEAD with this handler too; that must not use up the link.
		if c.Method() != fiber.MethodGet {
			return fiber.ErrMethodNotAllowed
		}
		script, err := svc.InstallScript(c.Context(), strings.Clone(c.Params("token")))
		if err != nil {
			return err
		}
		c.Set(fiber.HeaderContentType, "text/x-shellscript; charset=utf-8")
		c.Set(fiber.HeaderCacheControl, "no-store")
		return c.SendString(script)
	})
	app.Get("/agent/:file", func(c fiber.Ctx) error {
		program, ok := svc.Program(c.Params("file"))
		if !ok {
			return fiber.ErrNotFound
		}
		c.Set(fiber.HeaderContentType, fiber.MIMEOctetStream)
		return c.Send(program)
	})
}

// Register registers the server routes.
func Register(api fiber.Router, svc *server.Service, auth *authmw.Auth) {
	router := api.Group("/servers")
	read, write := auth.Require(permission.ServerRead), auth.Require(permission.ServerWrite)

	router.Get("/", read, func(c fiber.Ctx) error {
		servers, err := svc.List(c.Context())
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Daftar server", Data: servers})
	})

	router.Post("/", write, func(c fiber.Ctx) error {
		var body postServer
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		created, err := svc.Create(c.Context(), server.Input(body))
		if err != nil {
			return err
		}
		return c.Status(fiber.StatusCreated).JSON(types.Response{Message: "Server didaftarkan", Data: created})
	})

	router.Get("/:id", read, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		row, err := svc.Get(c.Context(), p.Id)
		return "Detail server", row, err
	}))

	router.Patch("/:id", write, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body patchServer
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		row, err := svc.Update(c.Context(), p.Id, server.Change(body))
		return "Server diubah", row, err
	}))

	router.Delete("/:id", write, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		return "Server dihapus", nil, svc.Delete(c.Context(), p.Id)
	}))

	router.Put("/:id/agent-key", write, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body putAgentKey
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		access, err := svc.ReplaceAgentKey(c.Context(), p.Id, body.PublicKey)
		return "Key PC diganti", access, err
	}))

	router.Post("/:id/enrollments", write, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		enrollment, err := svc.Enroll(c.Context(), p.Id)
		c.Status(fiber.StatusCreated)
		return "Link instalasi dibuat", enrollment, err
	}))

	router.Post("/:id/host-key/scan", write, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		key, trusted, err := svc.Scan(c.Context(), p.Id)
		return "Fingerprint server", fiber.Map{"algorithm": key.Algorithm, "fingerprint": key.Fingerprint, "trusted": trusted}, err
	}))

	router.Post("/:id/connect", write, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body postConnect
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		row, err := svc.Connect(c.Context(), p.Id, body.Fingerprint)
		return "Server terhubung", row, err
	}))

	router.Post("/:id/check", read, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		row, err := svc.Check(c.Context(), p.Id)
		return "Kesiapan server dicek", row, err
	}))
}
