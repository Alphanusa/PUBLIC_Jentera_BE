package router

import (
	"bufio"
	"bytes"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/alphanusa/public_jentera_be/api"
	"github.com/alphanusa/public_jentera_be/internal/common"

	"github.com/gofiber/fiber/v3"
)

// pathParam matches ":id" in a Fiber route and "{id}" in the spec; both become "{}".
var pathParam = regexp.MustCompile(`:[A-Za-z_]+|\{[A-Za-z_]+\}`)

func shape(method, path string) string {
	path = strings.TrimSuffix(pathParam.ReplaceAllString(path, "{}"), "/")
	return strings.ToUpper(method) + " " + path
}

// specOperations reads "method path" pairs from api/openapi.yaml. The file keeps
// paths at two spaces of indent and methods at four, which is all this needs.
// "x-planned: true" at six spaces marks an operation that has no code yet.
func specOperations(t *testing.T) (ops, planned map[string]bool) {
	t.Helper()
	ops, planned = map[string]bool{}, map[string]bool{}
	op := ""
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
			op = shape(methodLine.FindStringSubmatch(line)[1], current)
			ops[op] = true
		case inPaths && line == "      x-planned: true":
			planned[op] = true
		}
	}
	if len(ops) == 0 {
		t.Fatal("no operations found in api/openapi.yaml")
	}
	return ops, planned
}

// TestOpenAPICoversEveryRoute fails when a route is added without documenting it
// in api/openapi.yaml, or when the spec documents a route that no longer exists. A planned
// operation must not have a route: remove the mark together with adding it.
func TestOpenAPICoversEveryRoute(t *testing.T) {
	saved := common.ENV
	t.Cleanup(func() { common.ENV = saved })
	common.ENV.APP_ENV = "production" // /docs itself is not part of the API

	app := fiber.New()
	Init(app, testDeps())

	routes := map[string]bool{}
	for _, r := range app.GetRoutes(true) {
		if r.Method == fiber.MethodHead {
			continue
		}
		routes[shape(r.Method, r.Path)] = true
	}
	spec, planned := specOperations(t)

	var missing, stale []string
	for op := range routes {
		if !spec[op] {
			missing = append(missing, op)
		}
	}
	for op := range spec {
		if routes[op] == planned[op] {
			stale = append(stale, op)
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	if len(missing) > 0 {
		t.Errorf("routes missing from api/openapi.yaml:\n  %s", strings.Join(missing, "\n  "))
	}
	if len(stale) > 0 {
		t.Errorf("api/openapi.yaml documents routes that do not exist, or marks them as planned although they do:\n  %s", strings.Join(stale, "\n  "))
	}
}
