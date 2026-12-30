package controller

import (
	"context"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/approval"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	"github.com/alphanusa/public_jentera_be/internal/modules/approval/repository"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
	authservice "github.com/alphanusa/public_jentera_be/internal/modules/auth/service"
)

type listQuery struct {
	types.PaginationQuery
	Status   string    `query:"status" validate:"omitempty,oneof=pending approved denied expired cancelled"`
	ServerID uuid.UUID `query:"server_id"`
}

type postApprove struct {
	Always   bool   `json:"always"`
	ReturnTo string `json:"return_to" validate:"max=2000"`
}

type patchSettings struct {
	SudoConfirmation string `json:"sudo_confirmation" validate:"required,oneof=off basic mfa"`
	ReturnTo         string `json:"return_to" validate:"max=2000"`
}

// Kinds of actions that a repeated verification unlocks.
const (
	approveAction  = "sudo.approve"
	settingsAction = "settings.sudo_confirmation"
)

var errForbidden = core.NewError(fiber.StatusForbidden, "forbidden", "Akunmu tidak punya izin untuk ini")

// Confirmer asks a user to verify again before an action; *authservice.Service satisfies it.
type Confirmer interface {
	OnConfirmed(kind string, f authservice.ConfirmedFunc)
	RequireConfirmation(ctx context.Context, id authservice.Identity, level string, action authservice.Action, returnTo string) error
}

// Register registers the routes of sudo requests, their rules, and the settings.
func Register(api fiber.Router, svc *approval.Service, repo *repository.Repository, auth *authmw.Auth, logins Confirmer) {
	read, decide := auth.Require(permission.SessionRead), auth.Require(permission.SudoApprove)

	logins.OnConfirmed(approveAction, func(ctx context.Context, id authservice.Identity, action authservice.Action, proof approval.Confirmation) error {
		if !id.Permissions.Has(permission.SudoApprove) {
			return errForbidden
		}
		_, err := svc.Approve(ctx, action.ID, action.Always, action.Value, &proof)
		return err
	})
	logins.OnConfirmed(settingsAction, func(ctx context.Context, id authservice.Identity, action authservice.Action, _ approval.Confirmation) error {
		if !id.Permissions.Has(permission.SettingsManage) {
			return errForbidden
		}
		from, to, _ := strings.Cut(action.Value, " ")
		return svc.SetSudoConfirmation(ctx, from, to)
	})

	api.Get("/approvals", read, func(c fiber.Ctx) error {
		var query listQuery
		if err := c.Bind().Query(&query); err != nil {
			return err
		}
		page, err := repo.Page(c.Context(), repository.Filter{Status: query.Status, ServerID: query.ServerID}, &query.PaginationQuery)
		if err != nil {
			return err
		}
		approvals := make([]*approval.Approval, len(page.Items))
		for i := range page.Items {
			approvals[i] = approval.View(&page.Items[i])
		}
		return c.JSON(types.Response{Message: "Daftar permintaan izin", Data: approvals, Meta: page.Meta})
	})

	api.Get("/approvals/:id", read, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		request, err := svc.Get(c.Context(), p.Id)
		return "Detail permintaan izin", request, err
	}))

	api.Post("/approvals/:id/approve", decide, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body postApprove
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		level, err := svc.CheckApprove(c.Context(), p.Id, body.Always)
		if err != nil {
			return "", nil, err
		}
		if level != approval.ConfirmOff {
			return "", nil, logins.RequireConfirmation(c.Context(), authmw.Identity(c), level,
				authservice.Action{Kind: approveAction, ID: p.Id, Value: level, Always: body.Always}, body.ReturnTo)
		}
		request, err := svc.Approve(c.Context(), p.Id, body.Always, approval.ConfirmOff, nil)
		return "Diizinkan", request, err
	}))

	api.Post("/approvals/:id/deny", decide, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		request, err := svc.Deny(c.Context(), p.Id)
		return "Ditolak", request, err
	}))

	api.Get("/approval-rules", read, func(c fiber.Ctx) error {
		rules, err := svc.Rules(c.Context())
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Command yang selalu diizinkan", Data: rules})
	})

	api.Delete("/approval-rules/:id", decide, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		return "Izin permanen dicabut", nil, svc.RevokeRule(c.Context(), p.Id)
	}))

	api.Get("/settings", auth.Login(), func(c fiber.Ctx) error {
		settings, err := svc.Settings(c.Context())
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Pengaturan", Data: settings})
	})

	api.Patch("/settings", auth.Require(permission.SettingsManage), func(c fiber.Ctx) error {
		var body patchSettings
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		settings, err := svc.Settings(c.Context())
		if err != nil {
			return err
		}
		from, to := settings.SudoConfirmation, body.SudoConfirmation
		if from != to {
			// Also when turning it on, which shows whether the login provider can do it;
			// and at the stronger level, so nobody turns "mfa" off with less.
			return logins.RequireConfirmation(c.Context(), authmw.Identity(c), approval.Stronger(from, to),
				authservice.Action{Kind: settingsAction, Value: from + " " + to}, body.ReturnTo)
		}
		return c.JSON(types.Response{Message: "Pengaturan", Data: settings})
	})
}
