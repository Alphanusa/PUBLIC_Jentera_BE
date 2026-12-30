// Package api holds the OpenAPI description of the HTTP API.
package api

import _ "embed"

// Spec is served at /docs/openapi.yaml when APP_ENV=development.
//
//go:embed openapi.yaml
var Spec []byte
