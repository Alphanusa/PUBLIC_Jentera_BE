// Package api holds the OpenAPI description of the HTTP API.
package api

import (
	_ "embed"
	"regexp"
)

// Spec is served at /docs/openapi.yaml when APP_ENV=development.
//
//go:embed openapi.yaml
var Spec []byte

var version = regexp.MustCompile(`(?m)^  version: (\S+)$`)

// Version is info.version of Spec.
func Version() string { return string(version.FindSubmatch(Spec)[1]) }
