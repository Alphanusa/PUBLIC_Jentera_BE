-- Whether a command gets the terminal of its caller.
--
-- +goose Up
ALTER TABLE approval_requests ADD COLUMN terminal BOOLEAN NOT NULL DEFAULT false;
