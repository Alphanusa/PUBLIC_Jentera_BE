package sqlite

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"gorm.io/gorm"
)

func TestFailedMigrationLeavesTheDataAsItWas(t *testing.T) {
	first, err := migrations.ReadFile("migrations/00001_start.sql")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "jentera.db")
	files := fstest.MapFS{"00001_start.sql": {Data: first}}
	start := func() (*gorm.DB, error) { return open(t.Context(), path, files) }
	stop := func(db *gorm.DB) {
		pool, _ := db.DB()
		if err := pool.Close(); err != nil {
			t.Error(err)
		}
	}
	db, err := start()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE emergency.state SET note = 'lama'").Error; err != nil {
		t.Fatal(err)
	}
	stop(db)

	// The second step stays, unless the copy is put back.
	files["00002_note.sql"] = &fstest.MapFile{Data: []byte("-- +goose Up\nUPDATE emergency_state SET note = 'baru';\n")}
	files["00003_wrong.sql"] = &fstest.MapFile{Data: []byte("-- +goose Up\nDROP TABLE no_such_table;\n")}
	if _, err := start(); err == nil || !strings.Contains(err.Error(), "unchanged") {
		t.Fatalf("a failing migration: %v", err)
	}
	note := func(db *gorm.DB) (note string, version int) {
		if err := db.Raw("SELECT note, (SELECT max(version_id) FROM goose_db_version) FROM emergency.state").Row().Scan(&note, &version); err != nil {
			t.Fatal(err)
		}
		return
	}
	delete(files, "00002_note.sql")
	delete(files, "00003_wrong.sql")
	if db, err = start(); err != nil {
		t.Fatal(err)
	}
	if n, v := note(db); n != "lama" || v != 1 {
		t.Errorf("note %q at version %d, want the data from before", n, v)
	}
	stop(db)

	files["00002_note.sql"] = &fstest.MapFile{Data: []byte("-- +goose Up\nUPDATE emergency_state SET note = 'baru';\n")}
	if db, err = start(); err != nil {
		t.Fatal(err)
	}
	if n, v := note(db); n != "baru" || v != 2 {
		t.Errorf("note %q at version %d, want the migrated data", n, v)
	}
	stop(db)
	left, _ := os.ReadDir(filepath.Dir(path))
	names := []string{}
	for _, f := range left {
		names = append(names, f.Name())
	}
	if got := strings.Join(names, " "); got != "jentera.db jentera.db.sebelum-migrasi-1" {
		t.Errorf("files left: %s", got)
	}
}
