// Package events sends what changes to the browsers that are open.
package events

import (
	"context"

	"github.com/gofiber/contrib/v3/websocket"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/permission"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
)

// Register registers GET /events, a WebSocket described in docs/websocket.md.
func Register(ctx context.Context, api fiber.Router, hub *core.Events, auth *authmw.Auth) {
	permissions := []string{permission.ServerRead, permission.SessionRead}
	api.Get("/events", auth.RequireAny(permissions...), auth.Socket(ctx, permissions, func(s *authmw.Socket, _ any) {
		events, unsubscribe := hub.Subscribe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			if s.SendJSON(core.Event{Type: "ready"}) != nil {
				return
			}
			for event := range events {
				me := s.Identity()
				if event.UserID != uuid.Nil && event.UserID != me.User.ID || !me.Permissions.Has(event.Permission) {
					continue
				}
				if s.SendJSON(event) != nil {
					return
				}
			}
			// Too far behind: the browser connects again and fetches the lists.
			s.End(websocket.CloseTryAgainLater, "")
		}()
		for {
			// The browser sends nothing, but pongs and the close arrive here.
			if _, _, err := s.ReadMessage(); err != nil {
				break
			}
		}
		unsubscribe()
		<-done
	}))
}
