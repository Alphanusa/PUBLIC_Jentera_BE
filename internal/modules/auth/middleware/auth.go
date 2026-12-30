package middleware

import (
	"context"
	"slices"
	"strings"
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

// Identifier finds the user of a login token; *service.Service satisfies it.
type Identifier interface {
	Identify(ctx context.Context, token string) (service.Identity, error)
}

// Auth checks the login cookie and its permissions.
type Auth struct{ svc Identifier }

func New(svc Identifier) *Auth { return &Auth{svc: svc} }

type identityKey struct{}

// Token returns the login token of a request: the one of an app in the Authorization
// header or else the browser's cookie.
func Token(c fiber.Ctx) string {
	if token, ok := bearer(c); ok {
		return token
	}
	return c.Cookies(Cookie)
}

func bearer(c fiber.Ctx) (string, bool) {
	return strings.CutPrefix(c.Get(fiber.HeaderAuthorization), "Bearer ")
}

// CheckOrigin refuses requests that another site could make with the user's cookie:
// anything but GET and HEAD, and every WebSocket, needs the Origin of Jentera itself.
// Requests with an Authorization header do not use the cookie, and those to the paths in
// public use no login at all.
func CheckOrigin(publicURL string, public ...string) fiber.Handler {
	return func(c fiber.Ctx) error {
		safe := slices.Contains([]string{fiber.MethodGet, fiber.MethodHead}, c.Method()) && !websocket.IsWebSocketUpgrade(c)
		_, app := bearer(c)
		if !safe && !app && !slices.Contains(public, c.Path()) && c.Get(fiber.HeaderOrigin) != publicURL {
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
		id, err := a.svc.Identify(c.Context(), Token(c))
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
