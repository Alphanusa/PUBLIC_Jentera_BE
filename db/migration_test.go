package db

import (
	"database/sql"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// A migration whose version sorts below the newest applied one is applied, not
// refused. make new-module dates its migration now, which can sort below a
// migration dated later that the database already ran; two branches merged in
// the other order do the same. goose refuses such a migration by default, and
// the API then panics at every start.
//
// goose commits each migration and its version row, so this test cannot run in
// a pgtest transaction that is rolled back. It uses a connection of its own, and
// everything it creates, the version table included, lives in a throwaway schema
// that is dropped when the test ends.
func TestUpAppliesAMigrationBelowTheNewestApplied(t *testing.T) {
	sqlDB := openTestDB(t)
	schema := "goose_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := sqlDB.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := sqlDB.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
		}
	})
	migration := func(table string) *fstest.MapFile {
		return &fstest.MapFile{Data: fmt.Appendf(nil,
			"-- +goose Up\nCREATE TABLE %[1]s.%[2]s (id int);\n\n-- +goose Down\nDROP TABLE %[1]s.%[2]s;\n", schema, table)}
	}
	newer, older := migration("newer"), migration("older")
	up := func(fsys fs.FS) ([]*goose.MigrationResult, error) {
		p, err := newProvider(sqlDB, fsys, goose.WithTableName(schema+".goose_db_version"))
		if err != nil {
			t.Fatal(err)
		}
		return p.Up(t.Context())
	}

	if _, err := up(fstest.MapFS{"20261117140000_newer.sql": newer}); err != nil {
		t.Fatalf("apply the newer migration: %v", err)
	}
	results, err := up(fstest.MapFS{"20261117094500_older.sql": older, "20261117140000_newer.sql": newer})
	if err != nil {
		t.Fatalf("apply the older migration after the newer one: %v", err)
	}
	if len(results) != 1 || results[0].Source.Version != 20261117094500 {
		t.Errorf("applied %v, want only 20261117094500", results)
	}
	var created bool
	if err := sqlDB.QueryRow("SELECT to_regclass($1) IS NOT NULL", schema+".older").Scan(&created); err != nil || !created {
		t.Errorf("table %s.older exists = %v (err %v), want the older migration to have created it", schema, created, err)
	}
}

// openTestDB opens a connection pool of the test's own to TEST_DATABASE_URL,
// closed when the test ends. Like pgtest, it skips the test when the variable is
// not set (and fails with REQUIRE_TEST_DATABASE), and it only uses a database
// whose name contains "test".
func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("REQUIRE_TEST_DATABASE") != "" {
			t.Fatal("REQUIRE_TEST_DATABASE is set but TEST_DATABASE_URL is empty")
		}
		t.Skip("TEST_DATABASE_URL is not set; run the repository tests with make test-postgres")
	}
	u, err := url.Parse(dsn)
	if err != nil || !strings.Contains(strings.TrimPrefix(u.Path, "/"), "test") {
		t.Fatal(`TEST_DATABASE_URL must be a postgres:// URL of a database whose name contains "test"`)
	}
	gdb, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return sqlDB
}

// A module made by make new-module adds its migrations from an init function in
// its own file, after the package variables are set. The merged migrations are
// built when NewProvider asks for them, so such a source is included.
func TestMigrationsIncludeSourcesAddedLater(t *testing.T) {
	saved := migrationSources
	t.Cleanup(func() { migrationSources = saved })
	migrationSources = append(migrationSources, fstest.MapFS{
		"29990101000000_create_probes_table.sql": {Data: []byte("-- +goose Up\n")},
	})

	entries, err := fs.ReadDir(migrationsFS(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	var found, templates bool
	for _, e := range entries {
		found = found || e.Name() == "29990101000000_create_probes_table.sql"
		templates = templates || strings.HasSuffix(e.Name(), "_create_template_table.sql")
	}
	if !found || !templates {
		t.Fatalf("migrations: added source found = %v, built-in template migration found = %v", found, templates)
	}
}
