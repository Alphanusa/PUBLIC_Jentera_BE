package controller

import (
	"bufio"
	"context"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/log"

	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/recording"
	"github.com/alphanusa/public_jentera_be/core/terminal"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
)

// partTimeout is how long one part of a recording may take to be sent.
const partTimeout = time.Minute

// Register registers the routes of recordings.
func Register(api fiber.Router, svc *recording.Service, sessions *terminal.Service, auth *authmw.Auth) {
	api.Get("/sessions/:id/recording", auth.Require(permission.SessionRead), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		session, err := sessions.Get(c.Context(), params.Id)
		if err != nil {
			return err
		}
		playback, err := svc.Open(c.Context(), session.Ref(), session.Server)
		if err != nil {
			return err
		}
		disposition := "inline"
		if c.Query("download") == "true" {
			disposition = "attachment"
		}
		c.Set(fiber.HeaderContentType, "application/x-asciicast")
		c.Set(fiber.HeaderContentDisposition, disposition+`; filename="`+params.Id.String()+`.cast"`)
		c.Set(fiber.HeaderCacheControl, "no-store")
		ctx, conn := context.WithoutCancel(c.Context()), c.RequestCtx().Conn()
		return c.SendStreamWriter(func(w *bufio.Writer) {
			err := playback.WriteTo(ctx, w, func() error {
				_ = conn.SetWriteDeadline(time.Now().Add(partTimeout))
				return w.Flush()
			})
			if err != nil {
				log.Infow("Sending a recording ended early", "session_id", params.Id, "error", err)
			}
		})
	})

	api.Delete("/sessions/:id/recording", auth.Require(permission.SettingsManage), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		session, err := sessions.Get(c.Context(), p.Id)
		if err != nil {
			return "", nil, err
		}
		return "Rekaman dihapus", nil, svc.Delete(c.Context(), session.Ref(), session.Server)
	}))
}
