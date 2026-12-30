-- +goose Up
CREATE SCHEMA IF NOT EXISTS oauth;

-- Apps that registered themselves (RFC 7591). Apps with a client ID metadata document
-- are read from their own address and have no row. Rows that no connection uses are
-- deleted after a day.
CREATE TABLE oauth.clients (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    redirect_uris JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL
);

-- An app that waits for the user's answer. owner_id is the first user who opened it.
CREATE TABLE oauth.requests (
    id UUID PRIMARY KEY,
    client_id TEXT NOT NULL,
    app_name TEXT NOT NULL,
    app_host TEXT NOT NULL,
    redirect_uri TEXT NOT NULL,
    state TEXT NOT NULL,
    challenge TEXT NOT NULL,
    owner_id UUID,
    expires_at TIMESTAMPTZ NOT NULL
);

-- Authorization codes, access tokens, and refresh tokens, all as hashes. used_at is
-- when a code or a refresh token was exchanged: a second time means that it leaked.
CREATE TABLE oauth.tokens (
    hash BYTEA PRIMARY KEY,
    kind VARCHAR(10) NOT NULL,
    connection_id UUID NOT NULL REFERENCES connection.connections (id) ON DELETE CASCADE,
    client_id TEXT NOT NULL,
    redirect_uri TEXT NOT NULL,
    challenge TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    used_at TIMESTAMPTZ
);
CREATE INDEX idx_tokens_connection_id ON oauth.tokens (connection_id);
CREATE INDEX idx_tokens_expires_at ON oauth.tokens (expires_at);

-- +goose Down
DROP SCHEMA oauth CASCADE;
