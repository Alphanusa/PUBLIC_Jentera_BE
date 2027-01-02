-- What the work of an agent left behind, as it listed it in its report.
--
-- +goose Up
ALTER TABLE ai_runs ADD COLUMN results TEXT NOT NULL DEFAULT '[]';
