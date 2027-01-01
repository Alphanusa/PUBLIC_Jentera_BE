-- +goose Up
CREATE SCHEMA IF NOT EXISTS git;

-- Apps at a provider of git, such as GitHub Apps, that a person made from Jentera for their
-- terminals and agents. app_id, slug, and account are what the provider calls the app and
-- its owner there. secret is its private key, encrypted with SECRET_KEY. installations is
-- where the app may work, as last asked: the repos that the person chose.
CREATE TABLE git.apps (
    id UUID PRIMARY KEY,
    provider VARCHAR(20) NOT NULL,
    owner_id UUID NOT NULL,
    owner_name TEXT NOT NULL,
    name TEXT NOT NULL,
    app_id BIGINT NOT NULL,
    slug TEXT NOT NULL,
    account TEXT NOT NULL,
    organization BOOLEAN NOT NULL,
    secret BYTEA NOT NULL,
    installations JSONB NOT NULL,
    problem TEXT,
    checked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL,
    UNIQUE (provider, app_id)
);
CREATE INDEX idx_apps_owner_id ON git.apps (owner_id);

-- +goose Down
DROP SCHEMA git CASCADE;
