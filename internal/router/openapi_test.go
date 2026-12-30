package router

import (
	"bufio"
	"bytes"
	"regexp"
	"sort"
	"strings"
	"testing"

	"template/api"
	"template/internal/common"

	"github.com/gofiber/fiber/v3"
)

// pathParam matches ":id" in a Fiber route and "{id}" in the spec; both become "{}",
// so /v1/master/:category and /v1/master/:id compare equal to the spec's single
// /v1/master/{category_or_id}.
var pathParam = regexp.MustCompile(`:[A-Za-z_]+|\{[A-Za-z_]+\}`)

func shape(method, path string) string {
	path = strings.TrimSuffix(pathParam.ReplaceAllString(path, "{}"), "/")
	return strings.ToUpper(method) + " " + path
}

// specOperations reads "method path" pairs from api/openapi.yaml. The file keeps
// paths at two spaces of indent and methods at four, which is all this needs.
func specOperations(t *testing.T) map[string]bool {
	t.Helper()
	ops := map[string]bool{}
	pathLine := regexp.MustCompile(`^  (/\S*):\s*$`)
	methodLine := regexp.MustCompile(`^    (get|post|put|patch|delete):\s*$`)
	inPaths, current := false, ""
	scanner := bufio.NewScanner(bytes.NewReader(api.Spec))
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "paths:":
			inPaths = true
		case inPaths && line != "" && !strings.HasPrefix(line, " "):
			inPaths = false
		case inPaths && pathLine.MatchString(line):
			current = pathLine.FindStringSubmatch(line)[1]
		case inPaths && current != "" && methodLine.MatchString(line):
			ops[shape(methodLine.FindStringSubmatch(line)[1], current)] = true
		}
	}
	if len(ops) == 0 {
		t.Fatal("no operations found in api/openapi.yaml")
	}
	return ops
}

// TestOpenAPICoversEveryRoute fails when a route is added without documenting it
// in api/openapi.yaml, or when the spec documents a route that no longer exists.
func TestOpenAPICoversEveryRoute(t *testing.T) {
	saved := common.ENV
	t.Cleanup(func() { common.ENV = saved })
	common.ENV.AUTH_ALLOW_REGISTER = true // register only exists when enabled
	common.ENV.APP_ENV = "production"     // /docs itself is not part of the API

	app := fiber.New()
	Init(app, Deps{Centrifugo: common.NewCentrifugo()})

	routes := map[string]bool{}
	for _, r := range app.GetRoutes(true) {
		if r.Method == fiber.MethodHead {
			continue
		}
		routes[shape(r.Method, r.Path)] = true
	}
	spec := specOperations(t)

	var missing, stale []string
	for op := range routes {
		if !spec[op] {
			missing = append(missing, op)
		}
	}
	for op := range spec {
		if !routes[op] {
			stale = append(stale, op)
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	if len(missing) > 0 {
		t.Errorf("routes missing from api/openapi.yaml:\n  %s", strings.Join(missing, "\n  "))
	}
	if len(stale) > 0 {
		t.Errorf("api/openapi.yaml documents routes that do not exist:\n  %s", strings.Join(stale, "\n  "))
	}
}
