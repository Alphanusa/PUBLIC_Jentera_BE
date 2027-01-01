-- +goose Up
-- The command gets the terminal of its caller, so what is typed there goes to a root program.
ALTER TABLE approval.requests ADD COLUMN terminal BOOLEAN NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE approval.requests DROP COLUMN terminal;
