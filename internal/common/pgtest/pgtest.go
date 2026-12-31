// Package pgtest runs repository tests against a real PostgreSQL, the one at
// TEST_DATABASE_URL (a postgres:// URL). Without it the tests are skipped, so
// go test ./... works without a database; with REQUIRE_TEST_DATABASE=1 (set in
// CI) they fail instead, so they cannot be skipped by mistake.
//
// "sqlite:" instead runs them against a new database of the Local workspace. It has no
// logins, so only the repositories of the other modules work there.
//
// The database is opened and migrated, with the API's embedded migrations, once
// per test binary. Every test then works in its own transaction, rolled back when
// the test ends: tests leave nothing behind and do not see each other's rows. A
// repository's own transactions (db.Transaction) become savepoints inside it.
//
// The packages' test binaries run at the same time against the same database, so
// a test uses rows of its own (random emails and names) instead of fixed ones; two
// transactions that insert the same unique key would wait for each other.
//
// The tests migrate the database and hold row locks while they run, so it must be a
// database of their own: its name must contain "test".
package pgtest

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	migrations "github.com/alphanusa/public_jentera_be/db"
	"github.com/alphanusa/public_jentera_be/internal/sqlite"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

var (
	once   sync.Once
	shared *gorm.DB
	errDB  error
	// txs holds each running test's transaction, so that calling DB twice in one
	// test returns the same transaction instead of one that cannot see the other's rows.
	txs sync.Map // testing.TB -> *gorm.DB
)

// DB returns the test's transaction on the test database, rolled back when t ends;
// every call in the same test (not subtest) returns the same one. A statement that
// the test expects to fail (a unique violation, say) must run in db.Transaction,
// which becomes a savepoint: an error outside one aborts the whole transaction, and
// every later query of the test fails.
func DB(t testing.TB) *gorm.DB {
	t.Helper()
	db := Pool(t)
	if tx, ok := txs.Load(t); ok {
		return tx.(*gorm.DB)
	}

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin the test transaction: %v", tx.Error)
	}
	txs.Store(t, tx)
	t.Cleanup(func() {
		txs.Delete(t)
		if err := tx.Rollback().Error; err != nil {
			t.Errorf("roll back the test transaction: %v", err)
		}
	})
	return tx
}

// Pool returns the test database itself, for a test of what happens at the same time: a
// transaction is one connection, which breaks when a query in it is cancelled. The test
// deletes its own rows.
func Pool(t testing.TB) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("REQUIRE_TEST_DATABASE") != "" {
			t.Fatal("REQUIRE_TEST_DATABASE is set but TEST_DATABASE_URL is empty")
		}
		t.Skip("TEST_DATABASE_URL is not set; run the repository tests with make test-postgres")
	}
	once.Do(func() { shared, errDB = open(dsn) })
	if errDB != nil {
		t.Fatalf("test database: %v", errDB)
	}
	return shared
}

// open connects like common.OpenDB does (TranslateError turns unique and foreign
// key violations into gorm.ErrDuplicatedKey and gorm.ErrForeignKeyViolated) and
// applies the migrations. goose holds an advisory lock while it migrates, so test
// binaries that start at the same time take turns. A database that does not
// answer fails the tests within seconds instead of hanging them: connecting gives
// up after 10 seconds unless the URL sets connect_timeout, and migrating after two
// minutes.
func open(dsn string) (*gorm.DB, error) {
	if dsn == "sqlite:" {
		dir, err := os.MkdirTemp("", "jentera-test")
		if err != nil {
			return nil, err
		}
		return sqlite.Open(context.Background(), filepath.Join(dir, "test.db"))
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return nil, errors.New("TEST_DATABASE_URL must be a postgres:// URL")
	}
	if name := strings.TrimPrefix(u.Path, "/"); !strings.Contains(name, "test") {
		return nil, fmt.Errorf("TEST_DATABASE_URL names the database %q; use a database of the tests' own whose name contains \"test\", since they migrate it and lock rows while they run", name)
	}
	if q := u.Query(); q.Get("connect_timeout") == "" {
		q.Set("connect_timeout", "10")
		u.RawQuery = q.Encode()
	}

	db, err := gorm.Open(postgres.Open(u.String()), &gorm.Config{TranslateError: true, Logger: gormlogger.Discard})
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	provider, err := migrations.NewProvider(sqlDB)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := provider.Up(ctx); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return db, nil
}
