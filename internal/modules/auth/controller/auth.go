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
		id := authmw.Identity(c)
		return c.JSON(types.Response{Message: "User yang sedang masuk", Data: fiber.Map{
			"id": id.User.ID, "name": id.User.Name, "email": id.Email, "permissions": id.Permissions,
		}})
	})

	router.Post("/logout", auth.Login(), func(c fiber.Ctx) error {
		address, err := svc.Logout(c.Context(), c.Cookies(authmw.Cookie))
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
