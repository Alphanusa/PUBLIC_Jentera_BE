-- +goose Up
-- Where AI puts its work on the server. Empty means ~/projects.
ALTER TABLE server.servers ADD COLUMN project_folder TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE server.servers DROP COLUMN project_folder;
