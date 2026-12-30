package common

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestDSNKeepsSpecialCharacters(t *testing.T) {
	saved := ENV
	t.Cleanup(func() { ENV = saved })

	for _, password := range []string{"plain", "with space", "it's", `back\slash`, `'\ =`, ""} {
		ENV = Env{
			DB_HOST: "db.internal", DB_PORT: "5432", DB_USER: "app user", DB_PASSWORD: password,
			DB_NAME: "app", DB_SSL_MODE: "disable", DB_TIME_ZONE: "Asia/Jakarta",
		}
		cfg, err := pgconn.ParseConfig(dsn(30 * time.Second))
		if err != nil {
			t.Fatalf("password %q: %v", password, err)
		}
		if cfg.Password != password || cfg.User != "app user" || cfg.Host != "db.internal" || cfg.Database != "app" {
			t.Errorf("password %q: parsed user=%q password=%q host=%q db=%q", password, cfg.User, cfg.Password, cfg.Host, cfg.Database)
		}
		if got := cfg.RuntimeParams["statement_timeout"]; got != "30000" {
			t.Errorf("statement_timeout = %q, want 30000", got)
		}
		if got := cfg.RuntimeParams["TimeZone"]; got != "Asia/Jakarta" {
			t.Errorf("TimeZone = %q, want Asia/Jakarta", got)
		}
	}
}
