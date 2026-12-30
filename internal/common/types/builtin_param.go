package types

import (
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

type ParamId struct {
	Id uuid.UUID `uri:"id" validate:"required"`
}

// WithID is a handler for a route with an :id that answers with a message and data.
func WithID(f func(c fiber.Ctx, params ParamId) (message string, data any, err error)) fiber.Handler {
	return func(c fiber.Ctx) error {
		var params ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		message, data, err := f(c, params)
		if err != nil {
			return err
		}
		return c.JSON(Response{Message: message, Data: data})
	}
}
