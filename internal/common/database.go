package common

import (
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3/log"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// dsn builds the PostgreSQL connection string. A statementTimeout above zero adds
// statement_timeout, which pgx sends to Postgres as a session parameter, so every
// query on the connection is cancelled after that long.
func dsn(statementTimeout time.Duration) string {
	// TimeZone stays unquoted: the GORM postgres driver reads it from the DSN with a
	// regexp of its own and would pass the quotes on to Postgres. Zone names never
	// contain spaces or quotes.
	s := fmt.Sprintf("host=%s user=%s password=%s dbname=%s port=%s sslmode=%s TimeZone=%s",
		dsnValue(ENV.DB_HOST), dsnValue(ENV.DB_USER), dsnValue(ENV.DB_PASSWORD), dsnValue(ENV.DB_NAME),
		dsnValue(ENV.DB_PORT), dsnValue(ENV.DB_SSL_MODE), ENV.DB_TIME_ZONE)
	if statementTimeout > 0 {
		s += fmt.Sprintf(" statement_timeout=%d", statementTimeout.Milliseconds())
	}
	return s
}

// dsnValue quotes one value of a key=value connection string, so a password with a
// space, a quote or a backslash does not break it. It follows libpq's rules, which
// pgx uses too: wrap the value in single quotes and escape \ and ' with a backslash.
func dsnValue(v string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(v) + "'"
}

// OpenDB opens the application's connection pool, with the pool limits and the
// statement_timeout from the environment.
func OpenDB() (*gorm.DB, error) {
	log.Info("Using PostgreSQL database")
	db, err := gorm.Open(postgres.Open(dsn(time.Duration(ENV.DB_STATEMENT_TIMEOUT_SECONDS)*time.Second)), &gorm.Config{
		// Unique and foreign key violations come back as gorm.ErrDuplicatedKey and
		// gorm.ErrForeignKeyViolated, matched by SQLSTATE code; ErrorHandler turns
		// both into 409.
		TranslateError: true,
		// Written through slog as logfmt. "Record not found" is a normal 404, not an
		// error worth an ERROR line.
		Logger: gormlogger.NewSlogLogger(slog.Default(), gormlogger.Config{
			SlowThreshold:             200 * time.Millisecond,
			LogLevel:                  ENV.DB_ERROR_LEVEL,
			IgnoreRecordNotFoundError: true,
		}),
	})
	if err != nil {
		return nil, fmt.Errorf("connect to database: %w", err)
	}

	// Without limits database/sql opens connections without bound (and keeps only
	// two idle), so a burst of requests can use up Postgres' max_connections.
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(ENV.DB_MAX_OPEN_CONNS)
	sqlDB.SetMaxIdleConns(ENV.DB_MAX_IDLE_CONNS)
	sqlDB.SetConnMaxLifetime(time.Duration(ENV.DB_CONN_MAX_LIFETIME_MINUTES) * time.Minute)

	log.Infow("Database connection established",
		"max_open_conns", ENV.DB_MAX_OPEN_CONNS,
		"statement_timeout_seconds", ENV.DB_STATEMENT_TIMEOUT_SECONDS)
	return db, nil
}

// OpenMigrationDB opens a separate connection for migrations, without
// statement_timeout, so a long migration (for example an index on a big table) is
// not cancelled halfway. The caller closes it.
func OpenMigrationDB() (*sql.DB, error) {
	gdb, err := gorm.Open(postgres.Open(dsn(0)), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		return nil, err
	}
	return gdb.DB()
}
