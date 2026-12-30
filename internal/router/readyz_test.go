package router

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/types"

	"github.com/gofiber/fiber/v3"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// fakeCache answers Ping with ping (nil: at once); the probe uses no other method.
type fakeCache struct {
	common.CacheProvider
	ping func(context.Context) error
}

func (f fakeCache) Ping(ctx context.Context) error {
	if f.ping == nil {
		return nil
	}
	return f.ping(ctx)
}

// fakeConnector is a database/sql driver whose connections answer Ping with ping;
// the probe uses nothing else.
type fakeConnector struct{ ping func(context.Context) error }

func (f fakeConnector) Connect(context.Context) (driver.Conn, error) { return fakeConn(f), nil }
func (f fakeConnector) Driver() driver.Driver                        { return f }
func (f fakeConnector) Open(string) (driver.Conn, error)             { return fakeConn(f), nil }

type fakeConn struct{ ping func(context.Context) error }

func (c fakeConn) Ping(ctx context.Context) error    { return c.ping(ctx) }
func (fakeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not supported") }
func (fakeConn) Close() error                        { return nil }
func (fakeConn) Begin() (driver.Tx, error)           { return nil, errors.New("not supported") }

// fakeDB returns a GORM handle on a pool of fakeConnector connections.
func fakeDB(t *testing.T, ping func(context.Context) error) (*gorm.DB, *sql.DB) {
	t.Helper()
	sqlDB := sql.OpenDB(fakeConnector{ping})
	t.Cleanup(func() { _ = sqlDB.Close() })
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}
	return db, sqlDB
}

func answers(context.Context) error { return nil }

func hangs(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// Each check gives up after 2 seconds, and a pool whose connections are all in
// use counts as a reachable database instead of waiting for a free connection.
func TestReadyzChecks(t *testing.T) {
	for _, tc := range []struct {
		name              string
		dbPing, cachePing func(context.Context) error
		poolBusy          bool
		wantStatus        int
		database, cache   string
	}{
		{"all answer", answers, answers, false, fiber.StatusOK, "ok", "ok"},
		{"database hangs", hangs, answers, false, fiber.StatusServiceUnavailable, "unavailable", "ok"},
		{"cache hangs", answers, hangs, false, fiber.StatusServiceUnavailable, "ok", "unavailable"},
		{"pool busy", hangs, answers, true, fiber.StatusOK, "ok", "ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, sqlDB := fakeDB(t, tc.dbPing)
			if tc.poolBusy {
				sqlDB.SetMaxOpenConns(1)
				conn, err := sqlDB.Conn(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = conn.Close() })
			}
			app := fiber.New()
			app.Get("/readyz", readyz(Deps{DB: db, Cache: fakeCache{ping: tc.cachePing}}))

			start := time.Now()
			resp, err := app.Test(httptest.NewRequest("GET", "/readyz", nil), fiber.TestConfig{Timeout: 10 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			elapsed := time.Since(start)
			raw, _ := io.ReadAll(resp.Body)
			var body struct {
				Data map[string]string `json:"data"`
			}
			_ = json.Unmarshal(raw, &body)
			if resp.StatusCode != tc.wantStatus || body.Data["database"] != tc.database || body.Data["cache"] != tc.cache {
				t.Errorf("got %d %s, want %d with database %s and cache %s", resp.StatusCode, raw, tc.wantStatus, tc.database, tc.cache)
			}
			if elapsed > 2500*time.Millisecond {
				t.Errorf("took %v, want at most about 2.5s", elapsed)
			}
		})
	}
}

// A failed check answers 503 and names the dependency, but the error, which can
// carry hosts and credentials, stays in the log.
func TestReadyzReportsEachDependencyWithoutDetails(t *testing.T) {
	// Nothing listens on port 1, so the database ping fails at once.
	db, err := gorm.Open(postgres.Open("host=127.0.0.1 port=1 user=app password=s3cret dbname=app sslmode=disable"),
		&gorm.Config{DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		cacheErr error
		want     map[string]string
	}{
		{nil, map[string]string{"database": "unavailable", "cache": "ok"}},
		{errors.New("dial tcp 10.0.0.9:6379: connection refused"), map[string]string{"database": "unavailable", "cache": "unavailable"}},
	} {
		app := fiber.New()
		app.Get("/readyz", readyz(Deps{DB: db, Cache: fakeCache{ping: func(context.Context) error { return tc.cacheErr }}}))
		resp, err := app.Test(httptest.NewRequest("GET", "/readyz", nil))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		var body struct {
			types.Response
			Data map[string]string `json:"data"`
		}
		_ = json.Unmarshal(raw, &body)
		if resp.StatusCode != fiber.StatusServiceUnavailable || body.Data["database"] != tc.want["database"] || body.Data["cache"] != tc.want["cache"] {
			t.Errorf("cache error %v: got %d %s, want 503 with %v", tc.cacheErr, resp.StatusCode, raw, tc.want)
		}
		for _, secret := range []string{"127.0.0.1", "s3cret", "10.0.0.9", "refused"} {
			if strings.Contains(string(raw), secret) {
				t.Errorf("response %s leaks %q", raw, secret)
			}
		}
	}
}
