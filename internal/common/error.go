package common

import (
	"context"
	"errors"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/internal/common/types"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/log"
	"gorm.io/gorm"
)

// StoreError turns GORM's errors into the ones that core knows.
func StoreError(err error) error {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		return core.ErrNotFound
	case errors.Is(err, gorm.ErrDuplicatedKey):
		return core.ErrDuplicate
	}
	return err
}

// InternalError writes a 500 response. The raw error (which may contain SQL, table
// names or other internals) is always logged with the request ID, but it is only
// sent to the client when APP_ENV=development. An error caused by the request's
// deadline (REQUEST_TIMEOUT_SECONDS) is answered 503 "timeout" instead.
func InternalError(c fiber.Ctx, message string, err error) error {
	requestID := c.GetRespHeader(fiber.HeaderXRequestID)
	// The request's own context is checked too: GORM joins a failed statement's
	// error with the rollback's error as text, which drops DeadlineExceeded.
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(c.Context().Err(), context.DeadlineExceeded) {
		log.Warnw("Request timed out", "request_id", requestID, "error", err)
		return c.Status(fiber.StatusServiceUnavailable).JSON(types.Response{
			Message:   "Permintaan terlalu lama diproses",
			Error:     "timeout",
			RequestID: requestID,
		})
	}
	log.Errorw(message, "request_id", requestID, "error", err)

	response := types.Response{Message: "Terjadi kesalahan di server", Error: "internal", RequestID: requestID}
	if IsDevelopment() && err != nil {
		response.Message = err.Error()
	}
	return c.Status(fiber.StatusInternalServerError).JSON(response)
}
