-- +goose Up
-- Logins of the Android and desktop apps. name is what the app calls its device.
ALTER TABLE auth.logins ADD COLUMN app BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE auth.logins ADD COLUMN name TEXT NOT NULL DEFAULT 'Browser';

-- +goose Down
ALTER TABLE auth.logins DROP COLUMN name;
ALTER TABLE auth.logins DROP COLUMN app;
