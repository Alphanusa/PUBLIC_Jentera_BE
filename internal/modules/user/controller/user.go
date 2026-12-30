package controller

import (
	"strings"

	"template/internal/common"
	"template/internal/common/permission"
	"template/internal/common/types"
	authmw "template/internal/modules/auth/middleware"
	userrepo "template/internal/modules/user/repository"
	"template/internal/modules/user/service"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

// Nodes are the permission nodes this module checks; the router adds them to the
// catalog. Grant them to groups or users through /v1/auth.
var Nodes = []permission.Node{
	{Name: "user.user.list", Description: "List users and read them, showing only id and name"},
	{Name: "user.user.read", Description: "See users' full records (with user.user.list)"},
	{Name: "user.user.create", Description: "Create users"},
	{Name: "user.user.update", Description: "Update users and replace their passwords"},
	{Name: "user.user.delete", Description: "Delete users"},
}

// PostBodyUser: group_ids kosong berarti user masuk grup default.
type PostBodyUser struct {
	Name     string      `json:"name" validate:"required,max=100"`
	Email    string      `json:"email" validate:"required,email,max=100"`
	Password string      `json:"password" validate:"required,min=8,maxbytes=72"`
	GroupIDs []uuid.UUID `json:"group_ids"`
}

type PutBodyUser struct {
	Name     string `json:"name" validate:"required,max=100"`
	Email    string `json:"email" validate:"required,email,max=100"`
	Password string `json:"password" validate:"omitempty,min=8,maxbytes=72"`
}

// PublicUser adalah data user yang boleh dilihat tanpa node user.user.read: tanpa email.
type PublicUser struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// fullRecords reports whether the caller may see users' full records, not only
// their id and name.
func fullRecords(c fiber.Ctx) bool {
	return authmw.Permissions(c).Has("user.user.read")
}

var errorUserHandler = common.ErrorHandler{
	RecordNotFound: &types.Response{
		Message: "User not found",
	},
}

// Register mendaftarkan seluruh route user pada router.
func Register(api fiber.Router, svc *service.Service, auth *authmw.Auth) {
	router := api.Group("/user")

	router.Get("/", auth.Authenticate(), auth.Require("user.user.list"), func(c fiber.Ctx) error {
		var queryParams types.PaginationQuery
		if err := c.Bind().Query(&queryParams); err != nil {
			return err
		}

		var data, meta any
		if fullRecords(c) {
			page, err := common.Paginate[userrepo.User](c.Context(), svc.ListQuery(), &queryParams)
			if err != nil {
				return common.PageError(c, err)
			}
			data, meta = page.Items, page.Meta
		} else {
			// GORM hanya memilih kolom id dan name karena tujuannya PublicUser.
			page, err := common.Paginate[PublicUser](c.Context(), svc.ListQuery(), &queryParams)
			if err != nil {
				return common.PageError(c, err)
			}
			data, meta = page.Items, page.Meta
		}
		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Success get data",
			Data:    data,
			Meta:    meta,
		})
	})

	router.Post("/", auth.Authenticate(), auth.Require("user.user.create"), func(c fiber.Ctx) error {
		var body PostBodyUser
		if err := c.Bind().Body(&body); err != nil {
			return err
		}

		user, err := svc.Create(c.Context(), authmw.Permissions(c), body.Name, body.Email, body.Password, body.GroupIDs)
		if err != nil {
			return errorUserHandler.Handle(c, err)
		}

		return c.Status(fiber.StatusCreated).JSON(types.Response{
			Message: "Success create an user",
			Data:    user,
		})
	})

	router.Delete("/:id", auth.Authenticate(), auth.Require("user.user.delete"), auth.RequireSudo(), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}

		if err := svc.Delete(c.Context(), authmw.Permissions(c), params.Id); err != nil {
			return errorUserHandler.Handle(c, err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Success delete user",
		})
	})

	router.Put("/:id", auth.Authenticate(), auth.Require("user.user.update"), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		var body PutBodyUser
		if err := c.Bind().Body(&body); err != nil {
			return err
		}

		// Replacing the password or the email can take over the account, so it needs
		// a recent password confirmation (sudo) as well.
		current, err := svc.GetByID(c.Context(), params.Id)
		if err != nil {
			return errorUserHandler.Handle(c, err)
		}
		if body.Password != "" || !strings.EqualFold(body.Email, current.Email) {
			inSudo, err := auth.InSudo(c)
			if err != nil {
				return common.InternalError(c, "Internal server error", err)
			}
			if !inSudo {
				return authmw.SudoRequired(c)
			}
		}

		user, err := svc.Update(c.Context(), authmw.Permissions(c), current, body.Name, body.Email, body.Password)
		if err != nil {
			return errorUserHandler.Handle(c, err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "User updated successfully",
			Data:    user,
		})
	})

	router.Get("/:id", auth.Authenticate(), auth.Require("user.user.list"), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}

		user, err := svc.GetByID(c.Context(), params.Id)
		if err != nil {
			return errorUserHandler.Handle(c, err)
		}

		var data interface{} = user
		if !fullRecords(c) {
			data = PublicUser{ID: user.ID, Name: user.Name}
		}
		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "User fetched successfully",
			Data:    data,
		})
	})
}
