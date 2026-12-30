package controller

import (
	"template/internal/common"
	"template/internal/common/permission"
	"template/internal/common/types"
	authmw "template/internal/modules/auth/middleware"
	realtime "template/internal/modules/realtime/service"
	templaterepo "template/internal/modules/template/repository"
	"template/internal/modules/template/service"

	"github.com/gofiber/fiber/v3"
)

// Nodes are the permission nodes this module checks; the router adds them to the
// catalog. Grant them to groups or users through /v1/auth.
var Nodes = []permission.Node{
	{Name: "template.template.read", Description: "List and read templates"},
	{Name: "template.template.create", Description: "Create templates"},
	{Name: "template.template.update", Description: "Update templates"},
	{Name: "template.template.delete", Description: "Delete templates"},
}

// PostTemplate adalah body create dan update. Setiap string punya batas max sesuai
// kolomnya, sehingga yang lebih panjang dijawab 400, bukan error database.
type PostTemplate struct {
	Value string `json:"value" validate:"required,max=100"`
}

var errorTemplateHandler = common.ErrorHandler{
	RecordNotFound: &types.Response{
		Message: "Template not found",
	},
}

// Register mendaftarkan seluruh route template pada router.
func Register(api fiber.Router, svc *service.Service, auth *authmw.Auth, rt *realtime.Service) {
	router := api.Group("/template")

	// Every logged-in user may listen to service.ChangesChannel ("template:changes").
	rt.RegisterNamespace("template", func(realtime.Subscriber, string) bool { return true })

	// Create
	router.Post("/", auth.Authenticate(), auth.Require("template.template.create"), func(c fiber.Ctx) error {
		var body PostTemplate
		if err := c.Bind().Body(&body); err != nil {
			return err
		}

		template, err := svc.Create(c.Context(), body.Value)
		if err != nil {
			return errorTemplateHandler.Handle(c, err)
		}

		return c.Status(fiber.StatusCreated).JSON(types.Response{
			Message: "Template created successfully",
			Data:    template,
		})
	})

	// Read all
	router.Get("/", auth.Authenticate(), auth.Require("template.template.read"), func(c fiber.Ctx) error {
		var queryParams types.PaginationQuery
		if err := c.Bind().Query(&queryParams); err != nil {
			return err
		}

		page, err := common.Paginate[templaterepo.Template](c.Context(), svc.ListQuery(), &queryParams)
		if err != nil {
			return common.PageError(c, err)
		}
		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Success get data",
			Data:    page.Items,
			Meta:    page.Meta,
		})
	})

	// Read by ID
	router.Get("/:id", auth.Authenticate(), auth.Require("template.template.read"), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}

		template, err := svc.Get(c.Context(), params.Id)
		if err != nil {
			return errorTemplateHandler.Handle(c, err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Template fetched successfully",
			Data:    template,
		})
	})

	// Update
	router.Put("/:id", auth.Authenticate(), auth.Require("template.template.update"), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		var body PostTemplate
		if err := c.Bind().Body(&body); err != nil {
			return err
		}

		template, err := svc.Update(c.Context(), params.Id, body.Value)
		if err != nil {
			return errorTemplateHandler.Handle(c, err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Template updated successfully",
			Data:    template,
		})
	})

	// Delete
	router.Delete("/:id", auth.Authenticate(), auth.Require("template.template.delete"), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}

		if err := svc.Delete(c.Context(), params.Id); err != nil {
			return errorTemplateHandler.Handle(c, err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Template deleted successfully",
		})
	})
}
