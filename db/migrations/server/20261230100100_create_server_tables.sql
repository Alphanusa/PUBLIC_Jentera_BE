-- +goose Up
CREATE SCHEMA IF NOT EXISTS server;

-- login_key signs in to the server, permit_key signs sudo permits. Both private
-- keys are Ed25519 seeds, encrypted, and never leave Jentera. host_key is the key a
-- user confirmed, as in known_hosts ("ssh-ed25519 AAAA..."); NULL until then.
CREATE TABLE server.servers (
    id UUID PRIMARY KEY,
    name VARCHAR(100) NOT NULL UNIQUE,
    host VARCHAR(253) NOT NULL,
    port INTEGER NOT NULL,
    username VARCHAR(32) NOT NULL,
    environment VARCHAR(20) NOT NULL,
    tags JSONB NOT NULL,
    description VARCHAR(2000) NOT NULL,
    enabled BOOLEAN NOT NULL,
    login_key BYTEA NOT NULL,
    permit_key BYTEA NOT NULL,
    host_key TEXT,
    agent_version TEXT,
    sudo VARCHAR(10) NOT NULL,
    sudo_held_reason TEXT,
    readiness JSONB,
    last_connected_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);

-- Single-use install links.
CREATE TABLE server.enrollments (
    id UUID PRIMARY KEY,
    server_id UUID NOT NULL REFERENCES server.servers (id) ON DELETE CASCADE,
    token_hash BYTEA NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    used_at TIMESTAMPTZ
);
CREATE INDEX idx_enrollments_server_id ON server.enrollments (server_id, created_at);

-- +goose Down
DROP SCHEMA server CASCADE;
