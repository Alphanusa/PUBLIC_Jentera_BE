// Command newmodule creates a module from internal/modules/template: it copies the
// controller, and service and repository with their tests, under a new name, writes a
// CREATE migration for the module's schema and table, and documents its routes in
// api/modules/<name>.yaml. The module registers its migrations and its routes and
// permission nodes (<name>.<name>.read/create/update/delete) from two files of its
// own, db/migrations_<name>.go and internal/router/module_<name>.go. It only writes
// new files, so two branches that each add a module do not conflict.
//
// Usage, from the repository root:
//
//	make new-module NAME=product
//	go run ./cmd/newmodule product
package main

import (
	"fmt"
	"go/build"
	"go/format"
	"go/scanner"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	goModule     = "template" // module path in go.mod
	sourceModule = "template" // the module that is copied
)

var validName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: go run ./cmd/newmodule <name>   (lowercase letters, digits, underscores)")
		os.Exit(2)
	}
	if err := run(os.Args[1], time.Now().UTC()); err != nil {
		fmt.Fprintln(os.Stderr, "newmodule:", err)
		os.Exit(1)
	}
}

// names holds the spellings of the new module's name.
type names struct {
	pkg    string // product, order_item: package, folder, schema, route
	pascal string // Product, OrderItem: types and messages
	camel  string // product, orderItem: Go variables
	plural string // products, order_items: table name
}

func newNames(name string) names {
	parts := strings.Split(name, "_")
	var pascal strings.Builder
	for _, p := range parts {
		if p != "" {
			pascal.WriteString(strings.ToUpper(p[:1]) + p[1:])
		}
	}
	camel := strings.ToLower(pascal.String()[:1]) + pascal.String()[1:]
	return names{pkg: name, pascal: pascal.String(), camel: camel, plural: plural(name)}
}

// plural is a simple English plural for the table name; rename the table in the
// migration and TableName() if it reads wrong.
func plural(word string) string {
	switch {
	case strings.HasSuffix(word, "s"), strings.HasSuffix(word, "x"), strings.HasSuffix(word, "z"),
		strings.HasSuffix(word, "ch"), strings.HasSuffix(word, "sh"):
		return word + "es"
	case strings.HasSuffix(word, "y") && len(word) > 1 && !strings.ContainsRune("aeiou", rune(word[len(word)-2])):
		return word[:len(word)-1] + "ies"
	}
	return word + "s"
}

func run(name string, now time.Time) error {
	if !validName.MatchString(name) || strings.HasSuffix(name, "_") || strings.Contains(name, "__") {
		return fmt.Errorf("invalid name %q: use lowercase letters, digits, and single underscores, starting with a letter", name)
	}
	if token.IsKeyword(name) {
		return fmt.Errorf("invalid name %q: it is a Go keyword", name)
	}
	// The name becomes a Postgres schema, and the migration's Down drops it.
	if name == "public" || name == "information_schema" || strings.HasPrefix(name, "pg_") {
		return fmt.Errorf("invalid name %q: it is a Postgres system schema", name)
	}
	if constrainedFileName(name) {
		return fmt.Errorf("invalid name %q: files named after it would be built only in tests or on one platform (it ends in _test, an OS, or an architecture)", name)
	}
	n := newNames(name)

	srcDir := filepath.Join("internal", "modules", sourceModule)
	dstDir := filepath.Join("internal", "modules", n.pkg)
	migDir := filepath.Join("db", "migrations", n.pkg)
	dbFile := filepath.Join("db", "migrations_"+n.pkg+".go")
	routerFile := filepath.Join("internal", "router", "module_"+n.pkg+".go")
	specFile := filepath.Join("api", "modules", n.pkg+".yaml")
	if _, err := os.Stat(srcDir); err != nil {
		return fmt.Errorf("%s not found: run this from the repository root", srcDir)
	}
	if err := checkCollisions(srcDir, n); err != nil {
		return err
	}
	for _, path := range []string{dstDir, migDir, dbFile, routerFile, specFile} {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("%s already exists", path)
		}
	}

	// Prepare every change first, so nothing is written when one of them fails.
	dbSrc, err := format.Source([]byte(dbRegistration(n)))
	if err != nil {
		return err
	}
	routerSrc, err := format.Source([]byte(routerRegistration(n)))
	if err != nil {
		return err
	}

	specSrc, err := moduleSpec(filepath.Join("api", "openapi.yaml"), n)
	if err != nil {
		return err
	}

	files := map[string][]byte{}
	err = filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out, err := format.Source([]byte(rename(string(src), n)))
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		rel, _ := filepath.Rel(srcDir, path)
		rel = strings.ReplaceAll(rel, sourceModule, n.pkg) // template.go -> product.go
		files[filepath.Join(dstDir, rel)] = out
		return nil
	})
	if err != nil {
		return err
	}
	version, err := freeVersion(now)
	if err != nil {
		return err
	}
	migration := filepath.Join(migDir, fmt.Sprintf("%s_create_%s_table.sql", version, n.plural))
	files[migration] = []byte(migrationSQL(n))
	files[dbFile] = dbSrc
	files[routerFile] = routerSrc
	files[specFile] = specSrc

	for path, data := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return err
		}
	}

	fmt.Printf(`Created module %[1]s:
  %[2]s/ (controller, and service and repository with their tests)
  %[3]s
  registered by %[4]s and %[5]s, documented in %[7]s

Routes are under /v1/%[1]s; the table is "%[1]s".%[6]s. The routes check the
permission nodes %[1]s.%[1]s.read/create/update/delete: the admin group has them,
other groups get them through PUT /v1/auth/groups/{id}/permissions. Next:
  - rename the Value field and the value column to what the module stores;
  - if you use realtime, add {"name": "%[1]s"} to channel.namespaces in your
    Centrifugo config, or drop the publish calls from the service;
  - run the API (it migrates on start) or make run-migration ARGS=up.
`, n.pkg, dstDir, migration, dbFile, routerFile, n.plural, specFile)
	return nil
}

// constrainedFileName reports whether a Go file named after name (such as
// module_<name>.go or <name>.go) would be a test file or carry an implicit
// GOOS/GOARCH build constraint, so that Go would leave it out of normal builds.
// It asks go/build with an OS and architecture no file name can match.
func constrainedFileName(name string) bool {
	if strings.HasSuffix(name, "_test") {
		return true
	}
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH = "nosuchos", "nosucharch"
	ctx.BuildTags, ctx.ToolTags, ctx.ReleaseTags = nil, nil, nil
	ctx.OpenFile = func(string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("package p\n")), nil
	}
	ok, err := ctx.MatchFile(".", "module_"+name+".go")
	return err != nil || !ok
}

// checkCollisions refuses names that would not compile once renamed: the template
// module's local variable "template" becomes the module's name, so the name must
// not be an identifier those files already use (types, fiber, err, body, ...) or a
// predeclared one, and the migrations variable must not clash with package db.
func checkCollisions(srcDir string, n names) error {
	used := map[string]bool{}
	for _, name := range types.Universe.Names() {
		used[name] = true
	}
	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var s scanner.Scanner
		fset := token.NewFileSet()
		s.Init(fset.AddFile(path, -1, len(src)), src, nil, 0)
		for {
			_, tok, lit := s.Scan()
			if tok == token.EOF {
				break
			}
			if tok == token.IDENT && !strings.Contains(strings.ToLower(lit), sourceModule) {
				used[lit] = true
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, id := range []string{n.pkg, n.camel, n.pkg + "controller", n.pkg + "repo", n.pkg + "service"} {
		if used[id] {
			return fmt.Errorf("invalid name %q: %q is already an identifier in the module code; pick another name", n.pkg, id)
		}
	}
	dbFiles, err := filepath.Glob(filepath.Join("db", "*.go"))
	if err != nil {
		return err
	}
	for _, path := range dbFiles {
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(src), n.camel+"MigrationsFS") {
			return fmt.Errorf("invalid name %q: %sMigrationsFS already exists in package db", n.pkg, n.camel)
		}
	}
	return nil
}

// rename turns the template module's source into the new module's. The Go module
// path is also "template", so import paths are protected before the word swap.
func rename(src string, n names) string {
	src = strings.ReplaceAll(src, `"`+goModule+`/internal/modules/`+sourceModule+`/`, `"@@MODULE@@/internal/modules/@@NAME@@/`)
	src = strings.ReplaceAll(src, `"`+goModule+`/`, `"@@MODULE@@/`)
	src = strings.ReplaceAll(src, "template.templates", "@@TABLE@@")
	// Permission nodes ("template.template.read") use the package name.
	src = strings.ReplaceAll(src, sourceModule+"."+sourceModule+".", "@@NAME@@.@@NAME@@.")
	// One pass, so a name that itself contains "template" is not renamed twice.
	src = strings.NewReplacer(
		"Templates", n.pascal+"s",
		"templates", n.plural,
		"Template", n.pascal,
		"template", n.camel,
	).Replace(src)
	// The route, realtime namespace, and channel use the package name.
	src = strings.ReplaceAll(src, `"/`+n.camel+`"`, `"/`+n.pkg+`"`)
	src = strings.ReplaceAll(src, `RegisterNamespace("`+n.camel+`"`, `RegisterNamespace("`+n.pkg+`"`)
	src = strings.ReplaceAll(src, `"`+n.camel+`:changes"`, `"`+n.pkg+`:changes"`)
	src = strings.ReplaceAll(src, "@@TABLE@@", n.pkg+"."+n.plural)
	src = strings.ReplaceAll(src, "@@NAME@@", n.pkg)
	return strings.ReplaceAll(src, "@@MODULE@@", goModule)
}

// freeVersion returns a goose version (a UTC timestamp) that no migration in any
// module uses yet; goose refuses two files with the same version.
func freeVersion(now time.Time) (string, error) {
	existing, err := filepath.Glob(filepath.Join("db", "migrations", "*", "*.sql"))
	if err != nil {
		return "", err
	}
	used := map[string]bool{}
	for _, path := range existing {
		version, _, _ := strings.Cut(filepath.Base(path), "_")
		used[version] = true
	}
	for used[now.Format("20060102150405")] {
		now = now.Add(time.Second)
	}
	return now.Format("20060102150405"), nil
}

// dbRegistration is db/migrations_<name>.go: it embeds the module's migrations and
// adds them to the merged migrations (db.migrationSources).
func dbRegistration(n names) string {
	return fmt.Sprintf(`package db

import "embed"

// The migrations of the %[1]s module, made by make new-module. The init function
// adds them to migrationSources, which NewProvider merges.
//
//go:embed migrations/%[1]s/*.sql
var %[2]sMigrationsFS embed.FS

func init() {
	migrationSources = append(migrationSources, subFS(%[2]sMigrationsFS, "migrations/%[1]s"))
}
`, n.pkg, n.camel)
}

// routerRegistration is internal/router/module_<name>.go: it adds the module's
// permission nodes and routes to router.modules, which RouterV1 wires.
func routerRegistration(n names) string {
	return fmt.Sprintf(`package router

import (
	%[1]scontroller "%[2]s/internal/modules/%[1]s/controller"
	%[1]srepo "%[2]s/internal/modules/%[1]s/repository"
	%[1]sservice "%[2]s/internal/modules/%[1]s/service"
)

// The %[1]s module, made by make new-module. The init function adds its permission
// nodes and routes to modules, which RouterV1 wires after the built-in modules.
func init() {
	modules = append(modules, module{
		nodes: %[1]scontroller.Nodes,
		register: func(m moduleDeps) {
			%[1]scontroller.Register(m.Router, %[1]sservice.New(%[1]srepo.New(m.DB), m.Centrifugo), m.Auth, m.Realtime)
		},
	})
}
`, n.pkg, goModule)
}

func migrationSQL(n names) string {
	// The schema is quoted, so names that are reserved words in Postgres (order,
	// group, user) still work.
	return fmt.Sprintf(`-- +goose Up
-- +goose StatementBegin

CREATE SCHEMA IF NOT EXISTS "%[1]s";

CREATE TABLE "%[1]s".%[2]s (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    value VARCHAR(100),
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ
);

CREATE INDEX idx_%[1]s_%[2]s_deleted_at ON "%[1]s".%[2]s (deleted_at);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS "%[1]s".%[2]s;
DROP SCHEMA IF EXISTS "%[1]s" CASCADE;

-- +goose StatementEnd
`, n.pkg, n.plural)
}

// moduleSpec returns api/modules/<name>.yaml: the template module's paths, schema,
// response, and tag from the spec, renamed, in the layout and indentation of
// openapi.yaml, which the API merges in at start. The route coverage test in
// internal/router then finds the new module's routes documented.
func moduleSpec(path string, n names) ([]byte, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	spec := string(src)
	block := func(section, start string, indent int) (string, error) {
		text, err := yamlBlock(spec, section, start)
		if err != nil {
			return "", fmt.Errorf("%s: %w", path, err)
		}
		return indented(renameSpec(text, n), indent), nil
	}
	list, err := block("paths:", "  /v1/"+sourceModule+":", 2)
	if err != nil {
		return nil, err
	}
	one, err := block("paths:", "  /v1/"+sourceModule+"/{id}:", 2)
	if err != nil {
		return nil, err
	}
	schema, err := block("  schemas:", "    Template:", 4)
	if err != nil {
		return nil, err
	}
	response, err := block("  responses:", "    Template:", 4)
	if err != nil {
		return nil, err
	}
	return []byte(fmt.Sprintf(`# The %[1]s module's part of the API spec, made by make new-module. When the API
# starts, it adds each section to api/openapi.yaml at its "new-module:" marker, so
# keep this layout and indentation (see api/modules/README.md).
tags:
  - name: %[1]s
    description: %[2]s CRUD, generated from the template module.
paths:
%[3]s
%[4]scomponents:
  schemas:
%[5]s  responses:
%[6]s`, n.pkg, n.pascal, list, one, schema, response)), nil
}

// indented returns text with every non-empty line indented by n spaces.
func indented(text string, n int) string {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = strings.Repeat(" ", n) + l
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// yamlBlock returns the block that starts with the line start, the first one after
// the line section, up to the next line indented as much or less, without its
// indentation. Trailing blank lines are dropped.
func yamlBlock(src, section, start string) (string, error) {
	lines := strings.Split(src, "\n")
	i := 0
	for i < len(lines) && lines[i] != section {
		i++
	}
	for i < len(lines) && lines[i] != start {
		i++
	}
	if i == len(lines) {
		return "", fmt.Errorf("%q under %q not found", strings.TrimSpace(start), strings.TrimSpace(section))
	}
	indent := len(start) - len(strings.TrimLeft(start, " "))
	block := []string{lines[i][indent:]}
	for _, line := range lines[i+1:] {
		trimmed := strings.TrimLeft(line, " ")
		// A comment does not end the block, whatever its indentation.
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") && len(line)-len(trimmed) <= indent {
			break
		}
		if len(line) >= indent {
			line = line[indent:]
		}
		block = append(block, line)
	}
	for len(block) > 0 && strings.TrimSpace(block[len(block)-1]) == "" {
		block = block[:len(block)-1]
	}
	return strings.Join(block, "\n") + "\n", nil
}

// renameSpec renames the template module in a piece of the OpenAPI spec: paths,
// tags, and channels use the package name, schema names and operation ids the
// Pascal-case name.
func renameSpec(src string, n names) string {
	return strings.NewReplacer(
		"Templates", n.pascal+"s",
		"templates", n.plural,
		"Template", n.pascal,
		"template", n.pkg,
	).Replace(src)
}
