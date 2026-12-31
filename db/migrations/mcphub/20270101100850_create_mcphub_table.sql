-- +goose Up
CREATE SCHEMA IF NOT EXISTS mcphub;

-- MCP servers that a person added, for the AI apps and agents of that person. slug is the
-- name in Codex and Claude Code. url has no secret in it: that is in secret, encrypted
-- with SECRET_KEY, as are the tokens of a login. tools is the list that the server last
-- gave, and rules what the person decided for single tools; changing is for the other
-- tools that do not say that they only read.
CREATE TABLE mcphub.servers (
    id UUID PRIMARY KEY,
    owner_id UUID NOT NULL,
    owner_name TEXT NOT NULL,
    name TEXT NOT NULL,
    slug TEXT NOT NULL,
    url TEXT NOT NULL,
    note TEXT NOT NULL,
    auth VARCHAR(10) NOT NULL,
    secret BYTEA,
    status VARCHAR(20) NOT NULL,
    problem TEXT,
    checked_at TIMESTAMPTZ,
    instructions TEXT NOT NULL,
    tools JSONB NOT NULL,
    changing VARCHAR(10) NOT NULL,
    rules JSONB NOT NULL,
    call_limit INTEGER,
    restore_points BOOLEAN NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    UNIQUE (owner_id, slug)
);

-- +goose Down
DROP SCHEMA mcphub CASCADE;
