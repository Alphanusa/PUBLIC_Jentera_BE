package router

import (
	"io"
	"net/http/httptest"
	"testing"

	"template/internal/common"

	"github.com/gofiber/fiber/v3"
)

func TestHealthAndLivezAnswerAlike(t *testing.T) {
	app := fiber.New()
	Init(app, Deps{Centrifugo: common.NewCentrifugo()})

	for _, path := range []string{"/health", "/livez"} {
		resp, err := app.Test(httptest.NewRequest("GET", path, nil))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != fiber.StatusOK || string(body) != `{"message":"OK"}` {
			t.Errorf("GET %s: %d %s, want 200 {\"message\":\"OK\"}", path, resp.StatusCode, body)
		}
	}
}
