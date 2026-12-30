package router

import (
	"github.com/alphanusa/public_jentera_be/api"

	"github.com/gofiber/fiber/v3"
)

// docsPage renders api/openapi.yaml with Swagger UI from a CDN.
const docsPage = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Jentera API</title>
  <link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5/swagger-ui.css">
</head>
<body>
  <div id="swagger-ui"></div>
  <script src="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5/swagger-ui-bundle.js"></script>
  <script>
    window.ui = SwaggerUIBundle({ url: "/docs/openapi.yaml", dom_id: "#swagger-ui", persistAuthorization: true });
  </script>
</body>
</html>
`

// registerDocs serves the API reference at /docs and the spec at /docs/openapi.yaml.
// cmd/api skips the helmet headers for /docs, because Cross-Origin-Embedder-Policy
// would block the Swagger UI files from the CDN.
func registerDocs(app *fiber.App) {
	app.Get("/docs", func(c fiber.Ctx) error {
		c.Type("html", "utf-8")
		return c.SendString(docsPage)
	})
	app.Get("/docs/openapi.yaml", func(c fiber.Ctx) error {
		c.Set(fiber.HeaderContentType, "application/yaml")
		return c.Send(api.Spec)
	})
}
