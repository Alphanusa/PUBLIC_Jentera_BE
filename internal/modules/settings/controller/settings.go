// Package controller has the settings that everyone shares.
package controller

import (
	"context"
	"strings"

	"github.com/gofiber/fiber/v3"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/approval"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/recording"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
	authservice "github.com/alphanusa/public_jentera_be/internal/modules/auth/service"
)

type patchSettings struct {
	SudoConfirmation *string `json:"sudo_confirmation" validate:"omitnil,oneof=off basic mfa"`
	RecordingDays    *int    `json:"recording_days" validate:"omitnil,min=0,max=365"`
	ReturnTo         string  `json:"return_to" validate:"max=2000"`
}

type settings struct {
	SudoConfirmation string `json:"sudo_confirmation"`
	RecordingDays    int    `json:"recording_days"`
}

// confirmationAction is the action that a repeated verification unlocks.
const confirmationAction = "settings.sudo_confirmation"

// Register registers the routes of the settings.
func Register(api fiber.Router, approvals *approval.Service, recordings *recording.Service, auth *authmw.Auth, logins authservice.Confirmer) {
	logins.OnConfirmed(confirmationAction, func(ctx context.Context, id authservice.Identity, action authservice.Action, _ approval.Confirmation) error {
		if !id.Permissions.Has(permission.SettingsManage) {
			return core.NewError(fiber.StatusForbidden, "forbidden", "Akunmu tidak punya izin untuk ini")
		}
		from, to, _ := strings.Cut(action.Value, " ")
		return approvals.SetSudoConfirmation(ctx, from, to)
	})

	show := func(c fiber.Ctx) error {
		level, err := approvals.SudoConfirmation(c.Context())
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Pengaturan", Data: settings{level, recordings.Days()}})
	}
	api.Get("/settings", auth.Login(), show)

	api.Patch("/settings", auth.Require(permission.SettingsManage), func(c fiber.Ctx) error {
		var body patchSettings
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		if body.RecordingDays != nil {
			if err := recordings.SetDays(c.Context(), *body.RecordingDays); err != nil {
				return err
			}
		}
		if body.SudoConfirmation != nil {
			from, err := approvals.SudoConfirmation(c.Context())
			if err != nil {
				return err
			}
			if to := *body.SudoConfirmation; from != to {
				// Also when turning it on, which shows whether the login provider can do it;
				// and at the stronger level, so nobody turns "mfa" off with less.
				return logins.RequireConfirmation(c.Context(), authmw.Identity(c), approval.Stronger(from, to),
					authservice.Action{Kind: confirmationAction, Value: from + " " + to}, body.ReturnTo)
			}
		}
		return show(c)
	})
}
