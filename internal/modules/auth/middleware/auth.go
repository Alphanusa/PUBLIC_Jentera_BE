package middleware

import (
	"slices"
	"time"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/internal/modules/auth/service"

	"github.com/gofiber/contrib/v3/websocket"
	"github.com/gofiber/fiber/v3"
)

// Cookie holds the token of a login.
const Cookie = "jentera_session"

// WebSocket close codes, documented in docs/websocket.md.
const (
	CloseLoggedOut = 4401
	CloseForbidden = 4403
	CloseGone      = 4404
)

// recheck is how often an open WebSocket checks that its login still holds.
const recheck = 10 * time.Second

// Auth checks the login cookie and its permissions.
type Auth struct{ svc *service.Service }

func New(svc *service.Service) *Auth { return &Auth{svc: svc} }

type identityKey struct{}

// CheckOrigin refuses requests that another site could make with the user's cookie:
// anything but GET and HEAD, and every WebSocket, needs the Origin of Jentera itself.
func CheckOrigin(publicURL string) fiber.Handler {
	return func(c fiber.Ctx) error {
		safe := slices.Contains([]string{fiber.MethodGet, fiber.MethodHead}, c.Method()) && !websocket.IsWebSocketUpgrade(c)
		if !safe && c.Get(fiber.HeaderOrigin) != publicURL {
			return core.NewError(fiber.StatusForbidden, "bad_origin", "Permintaan ini tidak datang dari web Jentera")
		}
		return c.Next()
	}
}

// Login requires a logged-in user, whatever their permissions.
func (a *Auth) Login() fiber.Handler { return a.RequireAny() }

// Require requires a logged-in user with permission p.
func (a *Auth) Require(p string) fiber.Handler { return a.RequireAny(p) }

// RequireAny requires a logged-in user with at least one of the permissions.
func (a *Auth) RequireAny(permissions ...string) fiber.Handler {
	return func(c fiber.Ctx) error {
		id, err := a.svc.Identify(c.Context(), c.Cookies(Cookie))
		if err != nil {
			return err
		}
		if len(permissions) > 0 && !slices.ContainsFunc(permissions, id.Permissions.Has) {
			return core.NewError(fiber.StatusForbidden, "forbidden", "Akunmu tidak punya izin untuk ini")
		}
		c.Locals(identityKey{}, id)
		c.SetContext(core.WithActor(c.Context(), id.User))
		return c.Next()
	}
}

// Identity returns the user that a Require middleware let through.
func Identity(c fiber.Ctx) service.Identity {
	id, _ := c.Locals(identityKey{}).(service.Identity)
	return id
}
