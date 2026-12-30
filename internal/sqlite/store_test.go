package sqlite_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/internal/common/pgtest"
	"github.com/alphanusa/public_jentera_be/internal/sqlite"
)

func open(t *testing.T, path string) *gorm.DB {
	t.Helper()
	db, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeDB(t, db) })
	return db
}

func closeDB(t *testing.T, db *gorm.DB) {
	t.Helper()
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Close(); err != nil {
		t.Error(err)
	}
}

func installation(t *testing.T, db *gorm.DB) (id uuid.UUID) {
	t.Helper()
	if err := db.Raw("SELECT id FROM server.installation").Row().Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestReopenKeepsTheData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orang # 50% [a]?", "jentera.db")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db := open(t, path)
	id := installation(t, db)
	closeDB(t, db)
	if again := installation(t, open(t, path)); again != id || id == uuid.Nil {
		t.Errorf("installation is %s after a restart, was %s", again, id)
	}
}

func TestLeavesANewerDatabaseAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jentera.db")
	db := open(t, path)
	if err := db.Exec("INSERT INTO goose_db_version (version_id, is_applied) VALUES (9999, TRUE)").Error; err != nil {
		t.Fatal(err)
	}
	closeDB(t, db)
	if _, err := sqlite.Open(t.Context(), path); !errors.Is(err, sqlite.ErrNewer) {
		t.Errorf("opening a newer database: %v, want ErrNewer", err)
	}
}

// TestSameTables fails when a table of the server differs from the one here.
func TestSameTables(t *testing.T) {
	type column struct {
		Table, Name string
		Nullable    bool
	}
	columns := func(db *gorm.DB, query string) []column {
		var found []column
		if err := db.Raw(query).Scan(&found).Error; err != nil {
			t.Fatal(err)
		}
		slices.SortFunc(found, func(a, b column) int { return strings.Compare(a.Table+" "+a.Name, b.Table+" "+b.Name) })
		return found
	}
	want := columns(pgtest.DB(t), `SELECT table_schema || '_' || table_name AS "table", column_name AS name, is_nullable = 'YES' AS nullable
		FROM information_schema.columns WHERE table_schema NOT IN ('auth', 'push', 'oauth', 'task', 'public', 'pg_catalog', 'information_schema')`)
	got := columns(open(t, filepath.Join(t.TempDir(), "jentera.db")), `SELECT m.name AS "table", c.name AS name, c."notnull" = 0 AND c.pk = 0 AS nullable
		FROM sqlite_master AS m JOIN pragma_table_info(m.name) AS c
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite%' AND m.name <> 'goose_db_version'`)
	for _, c := range want {
		if !slices.Contains(got, c) {
			t.Errorf("the server has %+v, which differs here", c)
		}
	}
	for _, c := range got {
		if !slices.Contains(want, c) {
			t.Errorf("this database has %+v, which differs on the server", c)
		}
	}
	if len(want) == 0 {
		t.Error("the server has no tables")
	}
}
