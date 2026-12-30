// Package api holds the OpenAPI description of the HTTP API.
package api

import (
	"embed"
	"fmt"
	"io/fs"
	"strings"
)

//go:embed openapi.yaml modules
var files embed.FS

// Spec is openapi.yaml with the spec of every module in api/modules added at its
// markers, served at /docs/openapi.yaml when APP_ENV=development. A module file
// that cannot be merged stops the start.
var Spec = mustMerge(files)

func mustMerge(fsys fs.FS) []byte {
	spec, err := merge(fsys)
	if err != nil {
		panic("api/modules: " + err.Error())
	}
	return spec
}

// sections maps each section a module file may have to the marker it goes above
// in openapi.yaml. A module file uses the same layout and indentation as
// openapi.yaml, so its lines are added as they are.
var sections = map[string]string{
	"tags":                 "  # new-module: tags",
	"paths":                "  # new-module: paths",
	"components.schemas":   "    # new-module: schemas",
	"components.responses": "    # new-module: responses",
}

// merge returns openapi.yaml with the sections of every modules/*.yaml file, in
// file name order, inserted above their markers. Without module files it returns
// openapi.yaml unchanged. Each marker must be in openapi.yaml exactly once, so no
// section is dropped or doubled.
func merge(fsys fs.FS) ([]byte, error) {
	base, err := fs.ReadFile(fsys, "openapi.yaml")
	if err != nil {
		return nil, err
	}
	names, err := fs.Glob(fsys, "modules/*.yaml")
	if err != nil || len(names) == 0 {
		return base, err
	}
	added := map[string][]string{}
	for _, name := range names {
		src, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, err
		}
		parts, err := split(string(src))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for section, lines := range parts {
			added[section] = append(added[section], lines...)
		}
	}
	lines := strings.Split(string(base), "\n")
	out := make([]string, 0, len(lines))
	found := map[string]int{}
	for _, line := range lines {
		bare := strings.TrimSuffix(line, "\r")
		for section, marker := range sections {
			if bare == marker || strings.HasPrefix(bare, marker+" ") {
				out = append(out, added[section]...)
				found[section]++
			}
		}
		out = append(out, line)
	}
	for section, marker := range sections {
		if found[section] != 1 {
			return nil, fmt.Errorf("openapi.yaml has the marker %q %d times, want once", strings.TrimSpace(marker), found[section])
		}
	}
	return []byte(strings.Join(out, "\n")), nil
}

// split returns the lines of each section of a module file, keyed like sections.
// Comments and blank lines outside a section are dropped; anything else outside
// one is an error, so a section that would be lost is reported.
func split(src string) (map[string][]string, error) {
	parts := map[string][]string{}
	current, parent := "", ""
	for i, line := range strings.Split(src, "\n") {
		line = strings.TrimSuffix(line, "\r")
		trimmed := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))
		switch {
		case strings.HasPrefix(strings.TrimLeft(line, " "), "\t"):
			return nil, fmt.Errorf("line %d: indented with a tab; YAML needs spaces", i+1)
		case trimmed == "" || strings.HasPrefix(trimmed, "#"):
			if current != "" {
				parts[current] = append(parts[current], line)
			}
		case indent == 0:
			current, parent = "", ""
			switch trimmed {
			case "tags:", "paths:":
				current = strings.TrimSuffix(trimmed, ":")
			case "components:":
				parent = "components"
			default:
				return nil, fmt.Errorf("line %d: %q is not a section a module file may have (tags, paths, components)", i+1, trimmed)
			}
		case indent == 2 && parent == "components":
			switch trimmed {
			case "schemas:", "responses:":
				current = "components." + strings.TrimSuffix(trimmed, ":")
			default:
				return nil, fmt.Errorf("line %d: components.%s is not a section a module file may have (schemas, responses)", i+1, strings.TrimSuffix(trimmed, ":"))
			}
		case current == "":
			return nil, fmt.Errorf("line %d: %q is outside any section", i+1, trimmed)
		default:
			parts[current] = append(parts[current], line)
		}
	}
	for section, lines := range parts {
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
		parts[section] = lines
	}
	return parts, nil
}
