-- +goose Up
-- OWNER/NAME of a repo that git wants to use for the connection.
ALTER TABLE connection.access_requests ADD COLUMN repo TEXT;

-- +goose Down
DELETE FROM connection.access_requests WHERE kind = 'repo';
ALTER TABLE connection.access_requests DROP COLUMN repo;
