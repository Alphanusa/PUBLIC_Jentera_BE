-- +goose Up
-- Who added the server owns the Codex and Claude Code logins that were on it already.
ALTER TABLE server.servers ADD COLUMN created_by_id UUID, ADD COLUMN created_by_name TEXT;

-- +goose Down
ALTER TABLE server.servers DROP COLUMN created_by_id, DROP COLUMN created_by_name;
