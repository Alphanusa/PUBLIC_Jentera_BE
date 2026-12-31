-- +goose Up
-- Where AI puts its work on the server. Empty means ~/projects.
ALTER TABLE server_servers ADD COLUMN project_folder TEXT NOT NULL DEFAULT '';
