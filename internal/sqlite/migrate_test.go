package sqlite

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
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

// TestReleasedMigrationsStay fails when a migration changes that a released desktop app
// already ran: a database from that app would never get the change. Add a new file instead,
// and its hash here once an app is released with it.
func TestReleasedMigrationsStay(t *testing.T) {
	for name, want := range map[string]string{
		"00001_start.sql":          "6d47344d16f1999244a6e85f3d8436ba7589e9dc43d579b388191e69ed55278e",
		"00002_ai.sql":             "0ab4917495d49e398e1a473d185b0efa63f67e224d1e83e8e025a80750723933",
		"00003_task.sql":           "3a2d24ba62064be8cbec82e5db893d4c116922c4b10424fa997a3f6f683ffddb",
		"00004_project_folder.sql": "c06cec5f052cbb7af19ebe85d1977d770e27ef074d41a7e24b8d9026002009a1",
		"00005_profiles.sql":       "983d66c0701b9cb468766f9c6ab36d762985514f0b3b5cf63ea2548fb0b75e6a",
	} {
		content, err := migrations.ReadFile("migrations/" + name)
		if err != nil {
			t.Error(err)
			continue
		}
		// Git on Windows can change the ends of lines.
		sum := sha256.Sum256(bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n")))
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Errorf("%s has changed after its release: its hash is %s", name, got)
		}
	}
}
