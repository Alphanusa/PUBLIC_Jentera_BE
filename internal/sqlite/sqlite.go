// Package sqlite is the database of the Local workspace: SQLite that understands the SQL
// which the modules write for PostgreSQL.
package sqlite

import (
	"context"
	"database/sql/driver"
	"errors"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gorm.io/gorm"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// connector opens connections that translate what differs in spelling: schemas,
// parameters, and types.
type connector struct {
	driver *sqlite.Driver
	dsn    string
	// tables are the names in this database, such as "server_servers".
	tables map[string]bool
}

func newConnector(path string) *connector {
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path // C:/Users
	}
	return &connector{driver: &sqlite.Driver{}, dsn: (&url.URL{Scheme: "file", Path: path, RawQuery: url.Values{
		// WAL lets the screens read while a terminal writes. Immediate transactions wait for
		// their turn at the start, where waiting is possible.
		"_pragma": {"foreign_keys(1)", "journal_mode(WAL)", "synchronous(NORMAL)", "busy_timeout(10000)"},
		"_txlock": {"immediate"},
	}.Encode()}).String()}
}

func (c *connector) Driver() driver.Driver { return c.driver }

func (c *connector) Connect(context.Context) (driver.Conn, error) {
	inner, err := c.driver.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &conn{inner.(sqliteConn), c.tables}, nil
}

type sqliteConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

type conn struct {
	sqliteConn
	tables map[string]bool
}

func (c *conn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	stmt, err := c.sqliteConn.PrepareContext(ctx, translate(query, c.tables))
	return stmt, storeError(err)
}

func (c *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	result, err := c.sqliteConn.ExecContext(ctx, translate(query, c.tables), args)
	return result, storeError(err)
}

func (c *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.sqliteConn.QueryContext(ctx, translate(query, c.tables), args)
	return rows, storeError(err)
}

// timeFormat has a fixed width and one zone, because SQLite compares times as text. It
// keeps microseconds, as PostgreSQL does.
const timeFormat = "2006-01-02 15:04:05.000000-07:00"

// CheckNamedValue prepares a parameter.
func (c *conn) CheckNamedValue(value *driver.NamedValue) error {
	v, err := driver.DefaultParameterConverter.ConvertValue(value.Value)
	if err != nil {
		return err
	}
	if t, ok := v.(time.Time); ok {
		v = t.UTC().Format(timeFormat)
	}
	value.Value = v
	return nil
}

// Text in quotes, a table with its schema, a parameter, or a cast.
var differs = regexp.MustCompile(`'(?:[^']|'')*'|"?\b([a-z]+)"?\."?([a-z_]+)\b"?|\$([0-9]+)\b|::[a-z]+\b`)

func translate(query string, tables map[string]bool) string {
	return differs.ReplaceAllStringFunc(query, func(found string) string {
		switch found[0] {
		case '\'':
			return found
		case '$':
			return "?" + found[1:]
		case ':':
			return ""
		}
		parts := differs.FindStringSubmatch(found)
		if name := parts[1] + "_" + parts[2]; tables[name] {
			return name
		}
		return found // A column of an alias.
	})
}

func storeError(err error) error {
	var failed *sqlite.Error
	if errors.As(err, &failed) {
		switch failed.Code() {
		case sqlite3.SQLITE_CONSTRAINT_UNIQUE, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
			return errors.Join(gorm.ErrDuplicatedKey, err)
		case sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY:
			return errors.Join(gorm.ErrForeignKeyViolated, err)
		}
	}
	return err
}
