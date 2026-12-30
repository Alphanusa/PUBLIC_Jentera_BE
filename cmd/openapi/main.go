// Command openapi prints the OpenAPI spec as the API serves it: api/openapi.yaml
// with the spec of every module in api/modules merged in. CI lints its output.
//
// Usage, from the repository root:
//
//	go run ./cmd/openapi > openapi.merged.yaml
package main

import (
	"os"

	"template/api"
)

func main() {
	if _, err := os.Stdout.Write(api.Spec); err != nil {
		os.Exit(1)
	}
}
