package common

import (
	"errors"
	"reflect"
	"strconv"
	"strings"

	"template/internal/common/types"

	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/log"
)

// Validator checks the structs that c.Bind() fills against their `validate` tags.
// It is the app's fiber.Config.StructValidator, so every c.Bind().URI, Query, or
// Body call validates after parsing, and AppErrorHandler answers the failure.
type Validator struct {
	validate *validator.Validate
}

func NewValidator() *Validator {
	v := validator.New(validator.WithRequiredStructEnabled())
	// Report fields by the name the client uses (json, query, or uri tag), not by
	// the Go field name.
	v.RegisterTagNameFunc(func(f reflect.StructField) string {
		for _, tag := range []string{"json", "query", "uri"} {
			name, _, _ := strings.Cut(f.Tag.Get(tag), ",")
			if name == "-" {
				return ""
			}
			if name != "" {
				return name
			}
		}
		return f.Name
	})
	// maxbytes=N limits a string to N bytes; max counts characters. Passwords use
	// maxbytes=72, because bcrypt refuses longer ones.
	err := v.RegisterValidation("maxbytes", func(fl validator.FieldLevel) bool {
		n, err := strconv.Atoi(fl.Param())
		return err == nil && len(fl.Field().String()) <= n
	})
	if err != nil {
		panic(err)
	}
	return &Validator{validate: v}
}

func (v *Validator) Validate(out any) error {
	return v.validate.Struct(out)
}

// AppErrorHandler is the app's fiber.Config.ErrorHandler. It answers the errors that
// handlers and middleware return instead of writing a response:
//
//   - a failed `validate` rule: 400 "Validation error" with one entry per invalid
//     field, for example {"field": "password", "rule": "min", "param": "8"}; a
//     nested field keeps its path, such as "parts[0].etag";
//   - input that c.Bind() cannot parse: 400 "Failed to parse params", "query", or
//     "body" (see parseFailed);
//   - client errors raised by Fiber (404, 405, 413, ...): their status and message;
//   - anything else, including recovered panics: a generic 500.
func AppErrorHandler(c fiber.Ctx, err error) error {
	var fieldErrors validator.ValidationErrors
	if errors.As(err, &fieldErrors) {
		list := make([]types.FieldError, 0, len(fieldErrors))
		for _, fe := range fieldErrors {
			// Namespace is "<Struct>.<field path>"; the struct name means nothing to clients.
			_, field, _ := strings.Cut(fe.Namespace(), ".")
			list = append(list, types.FieldError{Field: field, Rule: fe.Tag(), Param: fe.Param()})
		}
		return c.Status(fiber.StatusBadRequest).JSON(types.Response{
			Message: "Validation error",
			Errors:  list,
		})
	}

	var bindErr *fiber.BindError
	if errors.As(err, &bindErr) {
		return parseFailed(c, bindErr.Source, bindErr.Field, bindErr.Err)
	}
	// c.Bind().Body returns this for a Content-Type it cannot decode.
	if errors.Is(err, fiber.ErrUnprocessableEntity) {
		return parseFailed(c, fiber.BindSourceBody, "", err)
	}

	var e *fiber.Error
	if errors.As(err, &e) && e.Code < fiber.StatusInternalServerError {
		return c.Status(e.Code).JSON(types.Response{
			Message: e.Message,
		})
	}
	return InternalError(c, "Internal server error", err)
}

// parseFailed answers input that c.Bind() cannot parse. The decoder's error names
// Go types ("cannot unmarshal number into Go struct field PostUser.name of type
// string"), so it is only sent to the client when APP_ENV=development; otherwise
// the client learns which field was wrong, if the decoder says so. The full error
// is always logged with the request ID.
func parseFailed(c fiber.Ctx, source, field string, err error) error {
	if source == fiber.BindSourceURI {
		source = "params"
	}
	log.Infow("Failed to parse "+source, "request_id", c.GetRespHeader(fiber.HeaderXRequestID), "error", err)

	detail := err.Error()
	if !IsDevelopment() {
		detail = "malformed " + source
		if field != "" {
			detail = "invalid value for " + field
		}
	}
	return c.Status(fiber.StatusBadRequest).JSON(types.Response{
		Message: "Failed to parse " + source,
		Error:   detail,
	})
}
