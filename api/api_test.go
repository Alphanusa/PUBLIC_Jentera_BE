package api

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

// Without module files the spec is openapi.yaml, byte for byte.
func TestSpecIsOpenAPIWithoutModules(t *testing.T) {
	base, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := merge(fstest.MapFS{
		"openapi.yaml":      {Data: base},
		"modules/README.md": {Data: []byte("# Module specs\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(spec, base) {
		t.Fatal("the merged spec differs from openapi.yaml although there are no module files")
	}
}

const probeSpec = `# The probe module's part of the spec.
tags:
  - name: probe
    description: The probe CRUD.
paths:
  /v1/probe:
    get:
      summary: List the probes

  /v1/probe/{id}:
    get:
      summary: Get one probe
components:
  schemas:
    Probe:
      title: The probe schema
  responses:
    Probe:
      description: The probe response.
`

// Each section of a module file lands above its marker, as it is written.
func TestModuleSectionsLandAboveTheirMarkers(t *testing.T) {
	base, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := merge(fstest.MapFS{
		"openapi.yaml":       {Data: base},
		"modules/probe.yaml": {Data: []byte(probeSpec)},
	})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(spec), "\n")
	index := func(text string) int {
		for i, l := range lines {
			if l == text || strings.HasPrefix(l, text+" (") {
				return i
			}
		}
		t.Fatalf("%q not in the merged spec", text)
		return -1
	}
	for _, c := range []struct{ last, marker string }{
		{"    description: The probe CRUD.", "  # new-module: tags"},
		{"      summary: Get one probe", "  # new-module: paths"},
		{"      title: The probe schema", "    # new-module: schemas"},
		{"      description: The probe response.", "    # new-module: responses"},
	} {
		if index(c.last)+1 != index(c.marker) {
			t.Errorf("%q is not right above %q", c.last, c.marker)
		}
	}
	if index("  /v1/probe/{id}:")-index("      summary: List the probes") != 2 {
		t.Error("the blank line between the two paths was not kept")
	}
	if strings.Contains(string(spec), "The probe module's part") {
		t.Error("the comment above the first section was copied into the spec")
	}
}

func TestModuleFilesWithOtherSectionsAreRefused(t *testing.T) {
	for name, src := range map[string]string{
		"top-level section":    "info:\n  title: Probe\n",
		"components section":   "components:\n  parameters:\n    Page: {}\n",
		"line outside section": "  /v1/probe:\n    get: {}\n",
		"tab":                  "paths:\n\t/v1/probe: {}\n",
	} {
		_, err := merge(fstest.MapFS{
			"openapi.yaml":       {Data: []byte(markersOnly)},
			"modules/probe.yaml": {Data: []byte(src)},
		})
		if err == nil || !strings.Contains(err.Error(), "modules/probe.yaml: line ") {
			t.Errorf("%s: err = %v, want the file and line", name, err)
		}
	}
}

const markersOnly = `tags:
  # new-module: tags
paths:
  # new-module: paths
components:
  schemas:
    # new-module: schemas
  responses:
    # new-module: responses
`

// A marker missing from openapi.yaml, or there twice, would drop or double a
// module's section without an error.
func TestEachMarkerMustBeThereOnce(t *testing.T) {
	module := fstest.MapFile{Data: []byte("paths:\n  /v1/probe:\n    get: {}\n")}
	for name, base := range map[string]string{
		"missing": strings.Replace(markersOnly, "  # new-module: paths\n", "", 1),
		"twice":   strings.Replace(markersOnly, "  # new-module: paths\n", "  # new-module: paths\n  # new-module: paths\n", 1),
	} {
		_, err := merge(fstest.MapFS{"openapi.yaml": {Data: []byte(base)}, "modules/probe.yaml": &module})
		if err == nil || !strings.Contains(err.Error(), "new-module: paths") {
			t.Errorf("%s marker: err = %v, want an error naming the marker", name, err)
		}
	}
	// Windows line endings in both files still match and merge.
	spec, err := merge(fstest.MapFS{
		"openapi.yaml":       {Data: []byte(strings.ReplaceAll(markersOnly, "\n", "\r\n"))},
		"modules/probe.yaml": {Data: []byte(strings.ReplaceAll(string(module.Data), "\n", "\r\n"))},
	})
	if err != nil || !strings.Contains(string(spec), "  /v1/probe:") {
		t.Errorf("CRLF files: err = %v, spec has the path = %v", err, strings.Contains(string(spec), "  /v1/probe:"))
	}
}
