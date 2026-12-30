package common

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"template/internal/common/types"

	"github.com/gofiber/fiber/v3"
)

type testParams struct {
	Category string `uri:"category" validate:"oneof=agency room"`
}

type testQuery struct {
	Size int `query:"page_size" validate:"max=100"`
}

type testPart struct {
	PartNumber int    `json:"part_number" validate:"min=1"`
	ETag       string `json:"etag" validate:"required"`
}

func TestMaxBytesCountsBytes(t *testing.T) {
	type password struct {
		Password string `validate:"maxbytes=72"`
	}
	v := NewValidator()
	for value, ok := range map[string]bool{
		strings.Repeat("a", 72): true,
		strings.Repeat("a", 73): false,
		strings.Repeat("é", 36): true,  // 72 bytes
		strings.Repeat("🔑", 19): false, // 19 characters, 76 bytes
	} {
		if err := v.Validate(password{value}); (err == nil) != ok {
			t.Errorf("%d bytes: error %v, want ok=%v", len(value), err, ok)
		}
	}
}

type testBody struct {
	Email    string     `json:"email" validate:"required,email"`
	Password string     `json:"password" validate:"min=8"`
	Parts    []testPart `json:"parts" validate:"dive"`
}

func TestBindErrorsAreAnsweredWithFieldsNamedLikeTheClient(t *testing.T) {
	app := fiber.New(fiber.Config{StructValidator: NewValidator(), ErrorHandler: AppErrorHandler})
	app.Post("/:category", func(c fiber.Ctx) error {
		var params testParams
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		var query testQuery
		if err := c.Bind().Query(&query); err != nil {
			return err
		}
		var body testBody
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		return c.SendStatus(fiber.StatusNoContent)
	})

	send := func(path, body string, contentType ...string) (int, types.Response) {
		t.Helper()
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Content-Type", append(contentType, "application/json")[0])
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		var out types.Response
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, out
	}

	for _, tc := range []struct {
		name, path, body string
		want             []types.FieldError
	}{
		{"params", "/hall", `{}`, []types.FieldError{{Field: "category", Rule: "oneof", Param: "agency room"}}},
		{"query", "/room?page_size=500", `{}`, []types.FieldError{{Field: "page_size", Rule: "max", Param: "100"}}},
		{"body", "/room", `{"password":"short","parts":[{"part_number":1,"etag":"a"},{"part_number":0}]}`, []types.FieldError{
			{Field: "email", Rule: "required"},
			{Field: "password", Rule: "min", Param: "8"},
			{Field: "parts[1].part_number", Rule: "min", Param: "1"},
			{Field: "parts[1].etag", Rule: "required"},
		}},
	} {
		status, out := send(tc.path, tc.body)
		if status != fiber.StatusBadRequest || out.Message != "Validation error" {
			t.Errorf("%s: status %d, message %q", tc.name, status, out.Message)
		}
		if len(out.Errors) != len(tc.want) {
			t.Errorf("%s: errors = %+v, want %+v", tc.name, out.Errors, tc.want)
			continue
		}
		for i := range tc.want {
			if out.Errors[i] != tc.want[i] {
				t.Errorf("%s: errors[%d] = %+v, want %+v", tc.name, i, out.Errors[i], tc.want[i])
			}
		}
	}

	for _, tc := range []struct {
		name, path, body, contentType, message string
	}{
		{"query", "/room?page_size=many", `{}`, "application/json", "Failed to parse query"},
		{"body", "/room", `{bad`, "application/json", "Failed to parse body"},
		{"content type", "/room", `email=a@b.co`, "text/plain", "Failed to parse body"},
	} {
		status, out := send(tc.path, tc.body, tc.contentType)
		if status != fiber.StatusBadRequest || out.Message != tc.message || out.Error == "" {
			t.Errorf("%s: status %d, response %+v, want 400 %q with the parse error", tc.name, status, out, tc.message)
		}
	}

	if status, _ := send("/room", `{"email":"a@b.co","password":"long enough"}`); status != fiber.StatusNoContent {
		t.Errorf("valid request: status %d, want 204", status)
	}
}

func TestParseErrorsHideDecoderDetailsOutsideDevelopment(t *testing.T) {
	app := fiber.New(fiber.Config{StructValidator: NewValidator(), ErrorHandler: AppErrorHandler})
	app.Post("/", func(c fiber.Ctx) error {
		var body testBody
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		return c.SendStatus(fiber.StatusNoContent)
	})
	logs := captureLogs(t)
	t.Cleanup(func() { ENV.APP_ENV = "" })

	const js = "application/json"
	for _, tc := range []struct {
		appEnv, contentType, body, wantError, wantLog string
	}{
		{"production", js, `{"email":5}`, "invalid value for email", "Go struct field testBody.email of type string"},
		{"production", js, `{"parts":[{"part_number":"one"}]}`, "invalid value for parts.0.part_number", "testBody.parts.0.part_number of type int"},
		{"production", js, `[]`, "malformed body", "Go value of type common.testBody"},
		{"production", js, `{bad`, "malformed body", "invalid character 'b'"},
		{"production", "text/plain", `email=a@b.co`, "malformed body", "Unprocessable Entity"},
		{"development", js, `{"email":5}`, "json: cannot unmarshal number into Go struct field testBody.email of type string", "testBody.email"},
	} {
		ENV.APP_ENV = tc.appEnv
		logs.Reset()
		req := httptest.NewRequest("POST", "/", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", tc.contentType)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		var out types.Response
		_ = json.Unmarshal(raw, &out)

		if resp.StatusCode != fiber.StatusBadRequest || out.Message != "Failed to parse body" || out.Error != tc.wantError {
			t.Errorf("APP_ENV=%s %s: status %d, response %s, want 400 with error %q", tc.appEnv, tc.body, resp.StatusCode, raw, tc.wantError)
		}
		// The decoder's own words stay in the log, at INFO: a client error.
		if !strings.Contains(logs.String(), tc.wantLog) || !strings.Contains(logs.String(), "level=INFO") {
			t.Errorf("APP_ENV=%s %s: log %q does not contain %q at INFO", tc.appEnv, tc.body, logs, tc.wantLog)
		}
	}
}
