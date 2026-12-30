package controller

import (
	"strings"
	"time"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/internal/common"
	commonmw "github.com/alphanusa/public_jentera_be/internal/common/middleware"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
	"github.com/alphanusa/public_jentera_be/internal/modules/auth/service"

	"github.com/gofiber/fiber/v3"
)

const stateCookie = "jentera_login"

type postToken struct {
	Code         string `json:"code" validate:"required,max=100"`
	CodeVerifier string `json:"code_verifier" validate:"required,min=43,max=128"`
}

type postConfirm struct {
	ConfirmationCode string `json:"confirmation_code" validate:"required,max=100"`
}

// Register registers the login routes.
func Register(api fiber.Router, svc *service.Service, auth *authmw.Auth, cache common.CacheProvider, publicURL string, loginMaxTime time.Duration) {
	router := api.Group("/auth")
	limit := commonmw.RateLimiter(commonmw.RateLimiterConfig{Cache: cache, Max: 30, Window: time.Minute,
		KeyGenerator: func(c fiber.Ctx) string { return "login:" + c.IP() }})

	setCookie := func(c fiber.Ctx, name, value string, maxAge time.Duration) {
		cookie := &fiber.Cookie{Name: name, Value: value, Path: "/", HTTPOnly: true, Secure: strings.HasPrefix(publicURL, "https:"),
			SameSite: fiber.CookieSameSiteLaxMode, MaxAge: int(maxAge.Seconds())}
		if value == "" {
			cookie.MaxAge, cookie.Expires = -1, time.Unix(1, 0)
		}
		c.Cookie(cookie)
	}

	router.Get("/login", limit, func(c fiber.Ctx) error {
		address, state, err := svc.StartLogin(c.Context(), c.Query("return_to"))
		if code := core.ErrorCode(err); code != "" {
			return c.Redirect().Status(fiber.StatusFound).To("/masuk?error=" + code)
		}
		if err != nil {
			return err
		}
		setCookie(c, stateCookie, state, 10*time.Minute)
		return c.Redirect().Status(fiber.StatusFound).To(address)
	})

	router.Get("/app/login", limit, func(c fiber.Ctx) error {
		var query service.AppLogin
		if err := c.Bind().Query(&query); err != nil {
			return err
		}
		if !service.AppRedirect(query.RedirectURI) {
			return &common.ValidationError{Errors: []types.FieldError{{Field: "redirect_uri", Rule: "app"}}}
		}
		address, state, err := svc.StartAppLogin(c.Context(), query)
		if err != nil {
			return err
		}
		setCookie(c, stateCookie, state, 10*time.Minute)
		return c.Redirect().Status(fiber.StatusFound).To(address)
	})

	router.Post("/app/token", limit, func(c fiber.Ctx) error {
		var body postToken
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		token, expires, err := svc.AppToken(c.Context(), body.Code, body.CodeVerifier)
		if err != nil {
			return err
		}
		c.Set(fiber.HeaderCacheControl, "no-store")
		return c.JSON(types.Response{Message: "Sudah masuk", Data: fiber.Map{"token": token, "expires_at": expires}})
	})

	router.Post("/app/confirm", auth.Login(), func(c fiber.Ctx) error {
		var body postConfirm
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		if err := svc.ConfirmApp(c.Context(), authmw.Identity(c), body.ConfirmationCode); err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Terverifikasi"})
	})

	router.Get("/logins", auth.Login(), func(c fiber.Ctx) error {
		logins, err := svc.Logins(c.Context(), authmw.Identity(c))
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Perangkat yang sedang masuk", Data: logins})
	})

	router.Delete("/logins/:id", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		return "Perangkat dikeluarkan", nil, svc.EndLogin(c.Context(), authmw.Identity(c), p.Id)
	}))

	router.Get("/callback", limit, func(c fiber.Ctx) error {
		path, token := svc.Finish(c.Context(), service.Callback{
			State: c.Query("state"), Code: c.Query("code"), Error: c.Query("error"),
			StateCookie: c.Cookies(stateCookie), LoginToken: c.Cookies(authmw.Cookie),
		})
		if token != "" {
			setCookie(c, authmw.Cookie, token, loginMaxTime)
			setCookie(c, stateCookie, "", 0)
		}
		return c.Redirect().Status(fiber.StatusFound).To(path)
	})

	router.Get("/me", auth.Login(), func(c fiber.Ctx) error {
		return Me(c, false)
	})

	router.Post("/logout", auth.Login(), func(c fiber.Ctx) error {
		address, err := svc.Logout(c.Context(), authmw.Token(c))
		if err != nil {
			return err
		}
		setCookie(c, authmw.Cookie, "", 0)
		data := fiber.Map{"logout_url": nil}
		if address != "" {
			data["logout_url"] = address
		}
		return c.JSON(types.Response{Message: "Sudah keluar", Data: data})
	})
}

// Me answers GET /v1/auth/me. Local says that this is the Local workspace of the desktop
// app, which has one user and no login.
func Me(c fiber.Ctx, local bool) error {
	id := authmw.Identity(c)
	return c.JSON(types.Response{Message: "User yang sedang masuk", Data: fiber.Map{
		"id": id.User.ID, "name": id.User.Name, "email": id.Email, "permissions": id.Permissions, "local": local,
	}})
}
