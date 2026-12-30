package controller

import (
	"template/internal/common"
	"template/internal/common/permission"
	"template/internal/common/types"
	authmw "template/internal/modules/auth/middleware"
	masterrepo "template/internal/modules/master/repository"
	"template/internal/modules/master/service"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

// Nodes are the permission nodes this module checks; the router adds them to the
// catalog. Grant them to groups or users through /v1/auth.
var Nodes = []permission.Node{
	{Name: "master.master.read", Description: "List and read master data"},
	{Name: "master.master.create", Description: "Create master data"},
	{Name: "master.master.update", Description: "Update master data"},
	{Name: "master.master.delete", Description: "Delete master data"},
}

type ParamsMaster struct {
	Category masterrepo.MasterCategory `uri:"category" validate:"required,oneof=agency room building"`
}

type PostBodyMaster struct {
	Value string `json:"value" validate:"required,max=100"`
}

type ParamsMasterWithId struct {
	Id       uuid.UUID                 `uri:"id" validate:"required"`
	Category masterrepo.MasterCategory `uri:"category" validate:"required,oneof=agency room building"`
}

// handleMasterError answers a service error; a missing record is a 404 that names
// the category, such as "room not found".
func handleMasterError(c fiber.Ctx, category masterrepo.MasterCategory, err error) error {
	errorHandler := common.ErrorHandler{
		RecordNotFound: &types.Response{Message: string(category) + " not found"},
	}
	return errorHandler.Handle(c, err)
}

// Register mendaftarkan seluruh route master pada router.
func Register(api fiber.Router, svc *service.Service, auth *authmw.Auth) {
	router := api.Group("/master")

	router.Post("/:category", auth.Authenticate(), auth.Require("master.master.create"), func(c fiber.Ctx) error {
		var params ParamsMaster
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		var body PostBodyMaster
		if err := c.Bind().Body(&body); err != nil {
			return err
		}

		master, err := svc.Create(c.Context(), params.Category, body.Value)
		if err != nil {
			return handleMasterError(c, params.Category, err)
		}

		return c.Status(fiber.StatusCreated).JSON(types.Response{
			Message: "Success create a " + string(params.Category),
			Data:    master,
		})
	})

	router.Get("/:category", auth.Authenticate(), auth.Require("master.master.read"), func(c fiber.Ctx) error {
		var params ParamsMaster
		if err := c.Bind().URI(&params); err != nil {
			return err
		}

		masters, err := svc.List(c.Context(), params.Category)
		if err != nil {
			return handleMasterError(c, params.Category, err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Success get " + string(params.Category),
			Data:    masters,
		})
	})

	router.Get("/:category/:id", auth.Authenticate(), auth.Require("master.master.read"), func(c fiber.Ctx) error {
		var params ParamsMasterWithId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}

		master, err := svc.Get(c.Context(), params.Id, params.Category)
		if err != nil {
			return handleMasterError(c, params.Category, err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Success get a " + string(params.Category),
			Data:    master,
		})
	})

	router.Put("/:category/:id", auth.Authenticate(), auth.Require("master.master.update"), func(c fiber.Ctx) error {
		var params ParamsMasterWithId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		var body PostBodyMaster
		if err := c.Bind().Body(&body); err != nil {
			return err
		}

		master, err := svc.Update(c.Context(), params.Id, params.Category, body.Value)
		if err != nil {
			return handleMasterError(c, params.Category, err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Success update a " + string(params.Category),
			Data:    master,
		})
	})

	router.Delete("/:category/:id", auth.Authenticate(), auth.Require("master.master.delete"), func(c fiber.Ctx) error {
		var params ParamsMasterWithId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}

		if err := svc.Delete(c.Context(), params.Id, params.Category); err != nil {
			return handleMasterError(c, params.Category, err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Success delete a " + string(params.Category),
		})
	})
}
