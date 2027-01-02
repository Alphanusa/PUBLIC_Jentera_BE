-- +goose Up
-- How many heavy commands may run on the server at once. 0 means any number.
ALTER TABLE server.servers ADD COLUMN heavy_limit INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE server.servers DROP COLUMN heavy_limit;
