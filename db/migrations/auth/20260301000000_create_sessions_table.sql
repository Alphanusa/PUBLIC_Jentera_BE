-- +goose Up
-- +goose StatementBegin

CREATE SCHEMA IF NOT EXISTS auth;

-- The refresh token is a random value that is never stored; token_hash holds its
-- SHA-256 (hex). expires_at slides on every refresh, absolute_expires_at is fixed at
-- login and caps the session's total lifetime. sudo_until is when the last password
-- confirmation (POST /v1/auth/sudo) stops covering sensitive actions; refreshed
-- access tokens carry it on.
CREATE TABLE auth.sessions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES "user".users(id) ON DELETE CASCADE,
    token_hash CHAR(64) NOT NULL,
    device_name VARCHAR(255) NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    ip_address VARCHAR(45) NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ NOT NULL,
    absolute_expires_at TIMESTAMPTZ NOT NULL,
    sudo_until TIMESTAMPTZ,
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL
);

CREATE UNIQUE INDEX idx_sessions_token_hash ON auth.sessions (token_hash);
CREATE INDEX idx_sessions_user_id ON auth.sessions (user_id);
CREATE INDEX idx_sessions_expires_at ON auth.sessions (expires_at);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS auth.sessions;

-- +goose StatementEnd
