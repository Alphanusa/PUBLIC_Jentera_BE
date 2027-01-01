package controller

import (
	"slices"
	"strings"

	"github.com/gofiber/fiber/v3"

	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/role"
	"github.com/alphanusa/public_jentera_be/core/skill"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
	connectioncontroller "github.com/alphanusa/public_jentera_be/internal/modules/connection/controller"
)

type body struct {
	Name    string        `json:"name"`
	About   string        `json:"about"`
	Needs   string        `json:"needs"`
	Worker  string        `json:"worker"`
	Leader  bool          `json:"leader"`
	Content skill.Content `json:"content"`
}

func read(c fiber.Ctx) (skill.Input, error) {
	var in body
	err := c.Bind().Body(&in)
	return skill.Input(in), err
}

// Register registers the routes with which a person keeps their skills.
func Register(api fiber.Router, svc *skill.Service, auth *authmw.Auth) {
	manage, viewer := auth.Require(permission.MCPManage), connectioncontroller.Viewer

	api.Get("/skills", manage, func(c fiber.Ctx) error {
		list, err := svc.List(c.Context(), viewer(c).ID)
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Daftar skill", Data: map[string]any{"skills": list, "roles": map[string]string{"leader": role.Leader, "worker": role.Worker}}})
	})
	api.Post("/skills", manage, func(c fiber.Ctx) error {
		in, err := read(c)
		if err != nil {
			return err
		}
		made, err := svc.Create(c.Context(), in)
		if err != nil {
			return err
		}
		return c.Status(fiber.StatusCreated).JSON(types.Response{Message: "Skill disimpan", Data: made})
	})
	api.Get("/skills/:id", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		one, err := svc.Get(c.Context(), viewer(c).ID, p.Id)
		return "Isi skill", one, err
	}))
	api.Put("/skills/:id", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		in, err := read(c)
		if err != nil {
			return "", nil, err
		}
		changed, err := svc.Update(c.Context(), viewer(c).ID, p.Id, in)
		return "Skill disimpan", changed, err
	}))
	api.Put("/skills/:id/enabled", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var in struct {
			Enabled *bool `json:"enabled" validate:"required"`
		}
		if err := c.Bind().Body(&in); err != nil {
			return "", nil, err
		}
		changed, err := svc.Enable(c.Context(), viewer(c).ID, p.Id, *in.Enabled)
		if *in.Enabled {
			return "Skill aktif", changed, err
		}
		return "Skill dinonaktifkan", changed, err
	}))
	api.Get("/skills/:id/files/content", manage, func(c fiber.Ctx) error {
		var p types.ParamId
		if err := c.Bind().URI(&p); err != nil {
			return err
		}
		data, version, err := svc.File(c.Context(), viewer(c).ID, p.Id, c.Query("path"))
		if err != nil {
			return err
		}
		c.Set(fiber.HeaderETag, `"`+version+`"`)
		// Never a page of this address, whatever is in the file.
		c.Set(fiber.HeaderContentType, fiber.MIMEOctetStream)
		c.Set(fiber.HeaderXContentTypeOptions, "nosniff")
		return c.Send(data)
	})
	api.Put("/skills/:id/files/content", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		match := strings.Trim(strings.TrimPrefix(c.Get(fiber.HeaderIfMatch), "W/"), `"`)
		// The request reuses its memory for the next one.
		version, err := svc.SaveFile(c.Context(), viewer(c).ID, p.Id, c.Query("path"), slices.Clone(c.Request().Body()), match)
		if err == nil {
			c.Set(fiber.HeaderETag, `"`+version+`"`)
		}
		return "File disimpan", nil, err
	}))
	api.Delete("/skills/:id/proposal", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		return "Usulan ditolak", nil, svc.Reject(c.Context(), viewer(c).ID, p.Id)
	}))
	api.Delete("/skills/:id", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		return "Skill dihapus", nil, svc.Delete(c.Context(), viewer(c).ID, p.Id)
	}))
}
