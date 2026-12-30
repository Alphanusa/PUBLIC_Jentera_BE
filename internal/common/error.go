package common

import (
	"context"
	"errors"

	"template/internal/common/types"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/log"
	"gorm.io/gorm"
)

// ErrorHandler maps errors from services and the database to HTTP responses:
// *ValidationError 400, *ForbiddenError 403, record not found 404, *ConflictError,
// duplicate key and foreign key 409, anything else 500. Each field overrides the default body for that case.
type ErrorHandler struct {
	RecordNotFound *types.Response
	DuplicateKey   *types.Response
	ForeignKey     *types.Response
}

// ConflictError is a request that is valid but conflicts with the current state,
// such as deleting a built-in group. ErrorHandler answers it with 409 and Reason.
type ConflictError struct {
	Reason string
}

func (e *ConflictError) Error() string {
	return e.Reason
}

// ForbiddenError is a request the caller may make in general but not with these
// values, such as granting a permission they do not hold. ErrorHandler answers it
// with 403, Code as the error and Reason as the message.
type ForbiddenError struct {
	Code   string
	Reason string
}

func (e *ForbiddenError) Error() string {
	return e.Reason
}

func (errorHandler *ErrorHandler) HandleWithDefaultMessage(c fiber.Ctx, err error, defaultMessage string) error {
	var verr *ValidationError
	if errors.As(err, &verr) {
		return c.Status(fiber.StatusBadRequest).JSON(types.Response{
			Message: "Validation error",
			Errors:  verr.Errors,
		})
	}

	var ferr *ForbiddenError
	if errors.As(err, &ferr) {
		return c.Status(fiber.StatusForbidden).JSON(types.Response{
			Message: ferr.Reason,
			Error:   ferr.Code,
		})
	}

	var cerr *ConflictError
	if errors.As(err, &cerr) {
		return c.Status(fiber.StatusConflict).JSON(types.Response{
			Message: "Conflict",
			Error:   cerr.Reason,
		})
	}

	if errors.Is(err, gorm.ErrRecordNotFound) {
		if errorHandler.RecordNotFound != nil {
			return c.Status(fiber.StatusNotFound).JSON(errorHandler.RecordNotFound)
		}
		return c.Status(fiber.StatusNotFound).JSON(types.Response{
			Message: "Data not found",
		})
	}

	// These two come from GORM's TranslateError (see OpenDB), which recognises the
	// SQLSTATE codes 23505 and 23503 whatever language the server writes its messages in.
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		if errorHandler.DuplicateKey != nil {
			return c.Status(fiber.StatusConflict).JSON(errorHandler.DuplicateKey)
		}
		return c.Status(fiber.StatusConflict).JSON(types.Response{
			Message: "Data already exists",
			Error:   "Duplicate entry",
		})
	}

	if errors.Is(err, gorm.ErrForeignKeyViolated) {
		if errorHandler.ForeignKey != nil {
			return c.Status(fiber.StatusConflict).JSON(errorHandler.ForeignKey)
		}
		return c.Status(fiber.StatusConflict).JSON(types.Response{
			Message: "Data conflicts with related data",
			Error:   "Foreign key violation",
		})
	}

	_defaultMessage := "Internal server error"
	if defaultMessage != "" {
		_defaultMessage = defaultMessage
	}

	return InternalError(c, _defaultMessage, err)
}

// InternalError writes a 500 response. The raw error (which may contain SQL, table
// names or other internals) is always logged with the request ID, but it is only
// sent to the client when APP_ENV=development. An error caused by the request's
// deadline (REQUEST_TIMEOUT_SECONDS) is answered 503 "Request timed out" instead.
func InternalError(c fiber.Ctx, message string, err error) error {
	requestID := c.GetRespHeader(fiber.HeaderXRequestID)
	// The request's own context is checked too: GORM joins a failed statement's
	// error with the rollback's error as text, which drops DeadlineExceeded.
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(c.Context().Err(), context.DeadlineExceeded) {
		log.Warnw("Request timed out", "request_id", requestID, "error", err)
		return c.Status(fiber.StatusServiceUnavailable).JSON(types.Response{
			Message:   "Request timed out",
			RequestID: requestID,
		})
	}
	log.Errorw(message, "request_id", requestID, "error", err)

	response := types.Response{
		Message:   message,
		RequestID: requestID,
	}
	if IsDevelopment() && err != nil {
		response.Error = err.Error()
	}
	return c.Status(fiber.StatusInternalServerError).JSON(response)
}

func (errorHandler *ErrorHandler) Handle(c fiber.Ctx, err error) error {
	return errorHandler.HandleWithDefaultMessage(c, err, "")
}

func NewErrorHandler() *ErrorHandler {
	return &ErrorHandler{}
}
