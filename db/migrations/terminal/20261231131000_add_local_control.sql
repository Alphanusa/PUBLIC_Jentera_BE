-- +goose Up
-- True while a person at the PC holds control. control_id is NULL then.
ALTER TABLE terminal.sessions ADD COLUMN control_local BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE terminal.sessions DROP COLUMN control_local;
