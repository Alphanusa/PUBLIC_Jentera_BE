package controller

import (
	"errors"

	"template/internal/common"
	"template/internal/common/types"
	authmw "template/internal/modules/auth/middleware"
	"template/internal/modules/realtime/service"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

// SubscriptionTokenBody names the channel the client wants to subscribe to.
type SubscriptionTokenBody struct {
	Channel string `json:"channel" validate:"required"`
}

// TokenResponse carries a Centrifugo JWT.
type TokenResponse struct {
	Token string `json:"token"`
}

// handleRealtimeError maps service errors: Centrifugo not configured 503, channel not
// allowed 403, anything else 500.
func handleRealtimeError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, service.ErrRealtimeDisabled):
		return c.Status(fiber.StatusServiceUnavailable).JSON(types.Response{
			Message: "Realtime is disabled",
			Error:   "Centrifugo is not configured (CENTRIFUGO_API_KEY or CENTRIFUGO_TOKEN_HMAC_SECRET_KEY is empty)",
		})
	case errors.Is(err, service.ErrChannelForbidden):
		return c.Status(fiber.StatusForbidden).JSON(types.Response{
			Message: "Channel not allowed",
		})
	}
	return common.InternalError(c, "Internal server error", err)
}

func subscriber(c fiber.Ctx) (service.Subscriber, error) {
	userID, ok := c.Locals("userId").(uuid.UUID)
	if !ok {
		return service.Subscriber{}, errors.New("missing user ID in request context")
	}
	return service.Subscriber{UserID: userID, Permissions: authmw.Permissions(c)}, nil
}

// Register adds the realtime routes. Both need a logged-in user.
func Register(api fiber.Router, svc *service.Service, auth *authmw.Auth) {
	router := api.Group("/realtime")

	// Connection token: pass it to the Centrifugo client SDK (and return a new one
	// from its getToken callback when it expires).
	router.Get("/connection-token", auth.Authenticate(), func(c fiber.Ctx) error {
		s, err := subscriber(c)
		if err != nil {
			return common.InternalError(c, "Internal server error", err)
		}
		token, err := svc.ConnectionToken(s.UserID)
		if err != nil {
			return handleRealtimeError(c, err)
		}
		return c.JSON(types.Response{
			Message: "Connection token",
			Data:    TokenResponse{Token: token},
		})
	})

	// Subscription token for one channel, allowed by the rule registered for its
	// namespace (see service.RegisterNamespace).
	router.Post("/subscription-token", auth.Authenticate(), func(c fiber.Ctx) error {
		s, err := subscriber(c)
		if err != nil {
			return common.InternalError(c, "Internal server error", err)
		}
		var body SubscriptionTokenBody
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		token, err := svc.SubscriptionToken(s, body.Channel)
		if err != nil {
			return handleRealtimeError(c, err)
		}
		return c.JSON(types.Response{
			Message: "Subscription token",
			Data:    TokenResponse{Token: token},
		})
	})
}
