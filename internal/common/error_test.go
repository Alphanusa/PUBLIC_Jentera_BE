package common

import (
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"template/internal/common/types"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/requestid"
	"gorm.io/gorm"
)

func TestInternalErrorHidesDetailsOutsideDevelopment(t *testing.T) {
	app := fiber.New()
	app.Use(requestid.New())
	app.Get("/", func(c fiber.Ctx) error {
		return InternalError(c, "Fetch failed", errors.New(`relation "user".users does not exist`))
	})

	for _, tc := range []struct {
		appEnv     string
		wantDetail bool
	}{
		{"production", false},
		{"", false},
		{"development", true},
	} {
		ENV.APP_ENV = tc.appEnv
		resp, err := app.Test(httptest.NewRequest("GET", "/", nil))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		body := string(raw)

		if resp.StatusCode != fiber.StatusInternalServerError {
			t.Errorf("APP_ENV=%q: status = %d, want 500", tc.appEnv, resp.StatusCode)
		}
		if got := strings.Contains(body, "does not exist"); got != tc.wantDetail {
			t.Errorf("APP_ENV=%q: detail in body = %v, want %v (body: %s)", tc.appEnv, got, tc.wantDetail, body)
		}
		rid := resp.Header.Get(fiber.HeaderXRequestID)
		if rid == "" || !strings.Contains(body, `"request_id":"`+rid+`"`) {
			t.Errorf("APP_ENV=%q: request id %q missing from body: %s", tc.appEnv, rid, body)
		}
	}
	ENV.APP_ENV = ""
}

func TestErrorHandlerMapsConstraintErrors(t *testing.T) {
	app := fiber.New()
	app.Get("/:case", func(c fiber.Ctx) error {
		errs := map[string]error{
			"duplicate":   fmt.Errorf("create user: %w", gorm.ErrDuplicatedKey),
			"foreign-key": fmt.Errorf("delete master: %w", gorm.ErrForeignKeyViolated),
			"not-found":   gorm.ErrRecordNotFound,
			"other":       errors.New("connection reset"),
			"conflict":    &ConflictError{Reason: "built-in group"},
			"forbidden":   &ForbiddenError{Code: "exceeds_own_permissions", Reason: "no"},
			"validation":  fmt.Errorf("create user: %w", &ValidationError{Errors: []types.FieldError{{Field: "group_ids", Rule: "exists"}}}),
		}
		return NewErrorHandler().Handle(c, errs[c.Params("case")])
	})

	for path, want := range map[string]int{
		"/duplicate":   fiber.StatusConflict,
		"/foreign-key": fiber.StatusConflict,
		"/not-found":   fiber.StatusNotFound,
		"/other":       fiber.StatusInternalServerError,
		"/validation":  fiber.StatusBadRequest,
		"/conflict":    fiber.StatusConflict,
		"/forbidden":   fiber.StatusForbidden,
	} {
		resp, err := app.Test(httptest.NewRequest("GET", path, nil))
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Errorf("%s: status = %d, want %d", path, resp.StatusCode, want)
		}
	}
}
