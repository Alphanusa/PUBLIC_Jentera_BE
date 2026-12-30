-- +goose Up
-- A background login has no browser. It keeps the refresh token of a user whose AI
-- connections still work after their last login ended, so that Jentera goes on
-- reading their permissions from the login provider.
ALTER TABLE auth.logins ADD COLUMN background BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
DELETE FROM auth.logins WHERE background;
ALTER TABLE auth.logins DROP COLUMN background;
