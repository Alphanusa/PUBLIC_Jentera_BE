-- +goose Up
CREATE SCHEMA IF NOT EXISTS push;

-- The key pair that identifies this Jentera to push services. One row, made at the first
-- start. The private key is encrypted with SECRET_KEY.
CREATE TABLE push.keys (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    public_key TEXT NOT NULL,
    private_key BYTEA NOT NULL
);

-- Where a login wants its notifications, one place per login. It ends with the login.
CREATE TABLE push.subscriptions (
    id UUID PRIMARY KEY,
    login_id UUID NOT NULL UNIQUE REFERENCES auth.logins (id) ON DELETE CASCADE,
    endpoint TEXT NOT NULL UNIQUE,
    p256dh TEXT NOT NULL,
    auth TEXT NOT NULL,
    name TEXT NOT NULL,
    kinds JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL
);

-- +goose Down
DROP SCHEMA push CASCADE;
