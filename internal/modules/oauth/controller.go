package oauth

import (
	"errors"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common"
	commonmw "github.com/alphanusa/public_jentera_be/internal/common/middleware"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
	connectioncontroller "github.com/alphanusa/public_jentera_be/internal/modules/connection/controller"
)

// Addresses that apps call themselves, without a browser's cookie. They need no Origin
// check, because what they send proves everything.
const (
	tokenPath    = "/oauth/token"
	registerPath = "/oauth/register"
	revokePath   = "/oauth/revoke"
)

// Paths are the addresses above.
var Paths = []string{tokenPath, registerPath, revokePath}

// MetadataPath is where apps learn how to sign in to the MCP address.
const MetadataPath = "/.well-known/oauth-protected-resource/mcp"

type postApprove struct {
	ConnectionID *uuid.UUID                       `json:"connection_id"`
	Label        string                           `json:"label" validate:"max=100"`
	Access       connectioncontroller.AccessInput `json:"access"`
}

// Register registers the addresses for apps on app, and the user's side on api.
func Register(app *fiber.App, api fiber.Router, svc *Service, auth *authmw.Auth, cache common.CacheProvider) {
	limit := func(name string, most int) fiber.Handler {
		return commonmw.RateLimiter(commonmw.RateLimiterConfig{Cache: cache, Max: most, Window: time.Minute,
			KeyGenerator: func(c fiber.Ctx) string { return "oauth-" + name + ":" + c.IP() }})
	}
	// Apps that run in a browser read these from their own site.
	open := func(c fiber.Ctx) error {
		c.Set(fiber.HeaderAccessControlAllowOrigin, "*")
		c.Set(fiber.HeaderCrossOriginResourcePolicy, "cross-origin")
		return c.Next()
	}

	server := fiber.Map{
		"issuer":                                         svc.publicURL,
		"authorization_endpoint":                         svc.publicURL + "/oauth/authorize",
		"token_endpoint":                                 svc.publicURL + tokenPath,
		"registration_endpoint":                          svc.publicURL + registerPath,
		"revocation_endpoint":                            svc.publicURL + revokePath,
		"scopes_supported":                               []string{scope},
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          grantTypes,
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"revocation_endpoint_auth_methods_supported":     []string{"none"},
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
	}
	resource := fiber.Map{
		"resource":                 svc.Resource(),
		"resource_name":            "Jentera",
		"authorization_servers":    []string{svc.publicURL},
		"scopes_supported":         []string{scope},
		"bearer_methods_supported": []string{"header"},
	}
	app.Get("/.well-known/oauth-authorization-server", open, func(c fiber.Ctx) error { return c.JSON(server) })
	app.Get("/.well-known/oauth-protected-resource", open, func(c fiber.Ctx) error { return c.JSON(resource) })
	app.Get(MetadataPath, open, func(c fiber.Ctx) error { return c.JSON(resource) })

	app.Get("/oauth/authorize", limit("authorize", 60), func(c fiber.Ctx) error {
		var a Authorization
		if err := c.Bind().Query(&a); err != nil {
			return c.Redirect().Status(fiber.StatusFound).To("/koneksi/izinkan?error=bad_request")
		}
		address, err := svc.Start(c.Context(), a)
		if err != nil {
			return err
		}
		return c.Redirect().Status(fiber.StatusFound).To(address)
	})

	// refused answers an app's mistake as OAuth asks for, and passes on the rest.
	refused := func(c fiber.Ctx, err error) error {
		var e *Error
		if errors.As(err, &e) {
			status := fiber.StatusBadRequest
			if e.Code == "invalid_client" {
				status = fiber.StatusUnauthorized
			}
			return c.Status(status).JSON(e)
		}
		return err
	}
	app.Post(tokenPath, open, limit("token", 600), func(c fiber.Ctx) error {
		c.Set(fiber.HeaderCacheControl, "no-store")
		tokens, err := svc.Exchange(c.Context(), Exchange{GrantType: c.FormValue("grant_type"), ClientID: c.FormValue("client_id"), Resource: c.FormValue("resource"),
			Code: c.FormValue("code"), RedirectURI: c.FormValue("redirect_uri"), CodeVerifier: c.FormValue("code_verifier"), RefreshToken: c.FormValue("refresh_token")})
		if err != nil {
			return refused(c, err)
		}
		return c.JSON(tokens)
	})
	app.Post(registerPath, open, limit("register", 30), func(c fiber.Ctx) error {
		var in Registration
		if err := c.Bind().JSON(&in); err != nil {
			return refused(c, &Error{"invalid_client_metadata", "the body is not JSON"})
		}
		client, err := svc.Register(c.Context(), in)
		if err != nil {
			return refused(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(client)
	})
	app.Post(revokePath, open, limit("revoke", 60), func(c fiber.Ctx) error {
		if err := svc.Revoke(c.Context(), c.FormValue("token")); err != nil {
			return err
		}
		return c.SendStatus(fiber.StatusOK)
	})

	manage := auth.Require(permission.MCPManage)
	api.Get("/connection-requests/:id", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		request, err := svc.Request(c.Context(), authmw.Identity(c).User.ID, p.Id)
		return "Aplikasi yang meminta tersambung", request, err
	}))
	api.Post("/connection-requests/:id/approve", manage, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body postApprove
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		address, err := svc.Approve(c.Context(), p.Id, body.ConnectionID, body.Label, body.Access.Access())
		return "Aplikasi diizinkan", fiber.Map{"redirect_url": address}, err
	}))
	api.Post("/connection-requests/:id/deny", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		address, err := svc.Deny(c.Context(), p.Id)
		return "Aplikasi ditolak", fiber.Map{"redirect_url": address}, err
	}))
}
