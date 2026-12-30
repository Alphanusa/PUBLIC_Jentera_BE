package sqlite

import (
	"testing"
)

func TestTranslate(t *testing.T) {
	tables := map[string]bool{"server_servers": true, "terminal_sessions": true, "approval_rules": true}
	for query, want := range map[string]string{
		`SELECT * FROM "server"."servers" WHERE "server"."servers"."id" = $1`: `SELECT * FROM server_servers WHERE server_servers."id" = ?1`,
		`JOIN server.servers AS v ON v.id = t.server_id`:                      `JOIN server_servers AS v ON v.id = t.server_id`,
		`UPDATE "terminal"."sessions" SET "name"=$1 WHERE id = $12`:           `UPDATE terminal_sessions SET "name"=?1 WHERE id = ?12`,
		`argv = $3::jsonb AND note = 'server.servers $1 it''s::jsonb'`:        `argv = ?3 AND note = 'server.servers $1 it''s::jsonb'`,
	} {
		if got := translate(query, tables); got != want {
			t.Errorf("translate(%s)\n got %s\nwant %s", query, got, want)
		}
	}
}
