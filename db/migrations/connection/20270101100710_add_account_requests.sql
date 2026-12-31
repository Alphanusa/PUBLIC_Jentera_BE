-- +goose Up
-- Where, and for which task, an AI wants to use an account that it has to ask for. The
-- account is the object.
ALTER TABLE connection.access_requests
    ADD COLUMN server_id UUID,
    ADD COLUMN server_name TEXT,
    ADD COLUMN task_id UUID,
    ADD COLUMN task_title TEXT;

-- +goose Down
DELETE FROM connection.access_requests WHERE kind = 'account';
ALTER TABLE connection.access_requests DROP COLUMN task_title, DROP COLUMN task_id, DROP COLUMN server_name, DROP COLUMN server_id;
