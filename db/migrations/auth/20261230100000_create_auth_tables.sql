-- +goose Up
CREATE SCHEMA IF NOT EXISTS auth;

-- Everyone who has logged in. sub is the user's id at the login provider and the
-- only thing that identifies them; name and email are for display.
CREATE TABLE auth.users (
    id UUID PRIMARY KEY,
    sub TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    email TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    last_login_at TIMESTAMPTZ NOT NULL
);

-- One row per logged-in browser. The cookie's token is stored as a hash and the
-- provider's refresh token encrypted. permissions come from the provider and are
-- read again when checked_at is older than PERMISSION_CHECK_MINUTES.
CREATE TABLE auth.logins (
    id UUID PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    token_hash BYTEA NOT NULL UNIQUE,
    permissions JSONB NOT NULL,
    refresh_token BYTEA,
    checked_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_logins_user_id ON auth.logins (user_id);

-- +goose Down
DROP SCHEMA auth CASCADE;
