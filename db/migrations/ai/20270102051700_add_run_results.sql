-- +goose Up
-- What the work of the agent left behind, as it listed it in its report: commits, pull
-- requests, files, and tests.
ALTER TABLE ai.runs ADD COLUMN results JSONB NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE ai.runs DROP COLUMN results;
