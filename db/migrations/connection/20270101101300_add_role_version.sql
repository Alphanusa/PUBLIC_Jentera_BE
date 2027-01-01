-- +goose Up
-- Which version of the guide of its role the chat got.
ALTER TABLE connection.chats ADD COLUMN role_version VARCHAR(16) NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE connection.chats DROP COLUMN role_version;
