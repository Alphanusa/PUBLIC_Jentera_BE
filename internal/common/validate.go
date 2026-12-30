package common

import (
	"errors"
	"net/http"
	"reflect"
	"regexp"
	"strings"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/internal/common/types"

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
	for name, pattern := range map[string]*regexp.Regexp{
		"osuser":  regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`), // that the install script accepts
		"aimodel": regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/\[\]-]*$`),
	} {
		if err := v.RegisterValidation(name, func(fl validator.FieldLevel) bool { return pattern.MatchString(fl.Field().String()) }); err != nil {
			panic(err)
		}
	}
	return &Validator{validate: v}
}

func (v *Validator) Validate(out any) error {
	return v.validate.Struct(out)
}

// AppErrorHandler is the app's fiber.Config.ErrorHandler. It answers the errors that
// handlers and middleware return instead of writing a response:
//
//   - an APIError: its own status, code, and message;
//   - a failed `validate` rule or a ValidationError: 400 "validation_error" with one
//     entry per invalid field, for example {"field": "port", "rule": "max", "param": "65535"};
//   - input that c.Bind() cannot parse: 400 "validation_error" (see parseFailed);
//   - core.ErrNotFound: 404 "not_found";
//   - client errors raised by Fiber (404, 405, 413, ...): their status;
//   - anything else, including recovered panics: a generic 500.
func AppErrorHandler(c fiber.Ctx, err error) error {
	var apiErr *core.APIError
	if errors.As(err, &apiErr) {
		return c.Status(apiErr.Status).JSON(types.Response{Message: apiErr.Message, Error: apiErr.Code, Data: apiErr.Data})
	}

	var fieldErrors validator.ValidationErrors
	if errors.As(err, &fieldErrors) {
		list := make([]types.FieldError, 0, len(fieldErrors))
		for _, fe := range fieldErrors {
			// Namespace is "<Struct>.<field path>"; the struct name means nothing to clients.
			_, field, _ := strings.Cut(fe.Namespace(), ".")
			list = append(list, types.FieldError{Field: field, Rule: fe.Tag(), Param: fe.Param()})
		}
		return invalid(c, list)
	}
	var verr *ValidationError
	if errors.As(err, &verr) {
		return invalid(c, verr.Errors)
	}

	var bindErr *fiber.BindError
	if errors.As(err, &bindErr) {
		return parseFailed(c, bindErr.Source, bindErr.Field, bindErr.Err)
	}
	// c.Bind().Body returns this for a Content-Type it cannot decode.
	if errors.Is(err, fiber.ErrUnprocessableEntity) {
		return parseFailed(c, fiber.BindSourceBody, "", err)
	}

	if errors.Is(StoreError(err), core.ErrNotFound) {
		return c.Status(fiber.StatusNotFound).JSON(types.Response{Message: "Data tidak ditemukan", Error: "not_found"})
	}

	var e *fiber.Error
	if errors.As(err, &e) && e.Code < fiber.StatusInternalServerError {
		// "Not Found" becomes "not_found".
		code := strings.ReplaceAll(strings.ToLower(http.StatusText(e.Code)), " ", "_")
		return c.Status(e.Code).JSON(types.Response{Message: e.Message, Error: code})
	}
	return InternalError(c, "Internal server error", err)
}

func invalid(c fiber.Ctx, list []types.FieldError) error {
	return c.Status(fiber.StatusBadRequest).JSON(types.Response{
		Message: "Isian tidak valid", Error: "validation_error", Errors: list,
	})
}

// parseFailed answers input that c.Bind() cannot parse. The decoder's error names
// Go types, so it is only sent to the client when APP_ENV=development; otherwise the
// client learns which field was wrong, if the decoder says so. The full error is
// always logged with the request ID.
func parseFailed(c fiber.Ctx, source, field string, err error) error {
	log.Infow("Failed to parse "+source, "request_id", c.GetRespHeader(fiber.HeaderXRequestID), "error", err)
	if field != "" && !IsDevelopment() {
		return invalid(c, []types.FieldError{{Field: field, Rule: "type"}})
	}
	message := "Isi permintaan tidak bisa dibaca"
	if IsDevelopment() {
		message += ": " + err.Error()
	}
	return c.Status(fiber.StatusBadRequest).JSON(types.Response{Message: message, Error: "validation_error"})
}
