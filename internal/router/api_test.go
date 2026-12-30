package router

import (
	"context"
	"io"
	"net/http/httptest"
	"testing"

	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/server"
	authservice "github.com/alphanusa/public_jentera_be/internal/modules/auth/service"

	"github.com/alphanusa/public_jentera_be/internal/common"

	"github.com/gofiber/fiber/v3"
)

func TestHealthAndLivezAnswerAlike(t *testing.T) {
	app := fiber.New()
	Init(app, testDeps())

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

// testDeps is enough to register the routes.
func testDeps() Deps {
	common.ENV.PUBLIC_URL = "https://jentera.example.com"
	cache := common.NewCache()
	vault, err := core.NewVault("a secret key of the tests, 32 characters")
	if err != nil {
		panic(err)
	}
	return Deps{Lifetime: context.Background(), DB: &gorm.DB{}, Cache: cache, Vault: vault, Agent: &server.AgentFiles{},
		Provider: authservice.NewProvider("https://login.example.com", "jentera", "secret", "https://jentera.example.com", "")}
}
