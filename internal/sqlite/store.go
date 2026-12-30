package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

//go:embed migrations/*.sql
var migrations embed.FS

// ErrNewer means that a newer version of the app has used the database. An older one could
// misread it, so it leaves the file alone.
var ErrNewer = errors.New("data workspace Lokal dibuat oleh versi aplikasi yang lebih baru. Perbarui aplikasinya")

// Open opens the database file, and makes or migrates it when needed. When a migration
// fails, the file is as it was before.
func Open(ctx context.Context, path string) (*gorm.DB, error) {
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return nil, err
	}
	return open(ctx, path, files)
}

func open(ctx context.Context, path string, files fs.FS) (*gorm.DB, error) {
	c := newConnector(path)
	existed := true
	if info, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) || err == nil && info.Size() == 0 {
		existed = false
	} else if err != nil {
		return nil, err
	}
	plain := sql.OpenDB(c)
	closed := false
	closePlain := func() {
		if !closed {
			closed = true
			_ = plain.Close()
		}
	}
	defer closePlain()
	steps, err := goose.NewProvider(goose.DialectSQLite3, plain, files)
	if err != nil {
		return nil, err
	}
	current, target, err := steps.GetVersions(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if current > target {
		return nil, ErrNewer
	}
	if current < target {
		backup := ""
		if existed && current > 0 {
			if backup, err = backUp(ctx, plain, path, current); err != nil {
				return nil, fmt.Errorf("backing up the database: %w", err)
			}
		}
		if _, err := steps.Up(ctx); err != nil {
			closePlain()
			if backup != "" {
				if restored := restore(backup, path); restored != nil {
					return nil, fmt.Errorf("migrating the database: %w; the copy from before is %s: %w", err, backup, restored)
				}
			}
			return nil, fmt.Errorf("migrating the database, which is unchanged: %w", err)
		}
		slog.Info("Database migrated", "from", current, "to", target, "backup", backup)
	}
	if _, err := plain.ExecContext(ctx, "INSERT INTO server_installation (id) SELECT ? WHERE NOT EXISTS (SELECT 1 FROM server_installation)", uuid.NewString()); err != nil {
		return nil, err
	}
	if c.tables, err = tablesOf(ctx, plain); err != nil {
		return nil, err
	}
	closePlain()

	pool := sql.OpenDB(c)
	pool.SetMaxOpenConns(8)
	// PostgreSQL's dialect, so that GORM writes the same SQL as on a server.
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: pool}), &gorm.Config{TranslateError: true, Logger: gormlogger.Discard})
	if err != nil {
		_ = pool.Close()
		return nil, err
	}
	return db, nil
}

func tablesOf(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'table'")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	tables := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		tables[name] = true
	}
	return tables, rows.Err()
}

// backUp writes a whole copy next to the database, and keeps only the newest one.
func backUp(ctx context.Context, db *sql.DB, path string, version int64) (string, error) {
	backup := fmt.Sprintf("%s.sebelum-migrasi-%d", path, version)
	temporary := backup + ".baru"
	if err := os.Remove(temporary); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", temporary); err != nil {
		return "", err
	}
	if err := os.Rename(temporary, backup); err != nil {
		return "", err
	}
	older, err := filepath.Glob(globSafe(path) + ".sebelum-migrasi-*")
	if err != nil {
		return "", err
	}
	for _, name := range older {
		if name != backup {
			_ = os.Remove(name)
		}
	}
	return backup, nil
}

// globSafe quotes the characters that Glob treats specially.
func globSafe(path string) string {
	var safe []rune
	for _, r := range path {
		if r == '[' || r == '*' || r == '?' {
			safe = append(safe, '[', r, ']')
			continue
		}
		safe = append(safe, r)
	}
	return string(safe)
}

// restore puts the copy back. The copy stays, in case this fails halfway.
func restore(backup, path string) error {
	for _, extra := range []string{"-wal", "-shm"} {
		if err := os.Remove(path + extra); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	from, err := os.Open(backup)
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	temporary := path + ".baru"
	to, err := os.OpenFile(temporary, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(to, from)
	if err := errors.Join(err, to.Close()); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}
