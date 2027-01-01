-- Apps at a provider of git for the terminals and agents, and repos that an AI asks for.
--
-- +goose Up
CREATE TABLE git_apps (
    id TEXT PRIMARY KEY,
    provider TEXT NOT NULL,
    owner_id TEXT NOT NULL,
    owner_name TEXT NOT NULL,
    name TEXT NOT NULL,
    app_id INTEGER NOT NULL,
    slug TEXT NOT NULL,
    account TEXT NOT NULL,
    organization BOOLEAN NOT NULL,
    secret BLOB NOT NULL,
    installations TEXT NOT NULL,
    problem TEXT,
    checked_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL,
    UNIQUE (provider, app_id)
);
CREATE INDEX idx_apps_owner_id ON git_apps (owner_id);

ALTER TABLE connection_access_requests ADD COLUMN repo TEXT;
