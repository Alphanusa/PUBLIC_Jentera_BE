-- +goose Up
CREATE SCHEMA IF NOT EXISTS approval;

-- "Always allow exactly this command" on one server. The server knows nothing of
-- these: Jentera signs every call, so revoking works at once.
CREATE TABLE approval.rules (
    id UUID PRIMARY KEY,
    server_id UUID NOT NULL REFERENCES server.servers (id) ON DELETE CASCADE,
    exe TEXT NOT NULL,
    argv JSONB NOT NULL,
    created_by_id UUID NOT NULL,
    created_by_name TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ
);
CREATE INDEX idx_rules_server_id ON approval.rules (server_id);

-- raw is the request exactly as jentera-sudo sent it: the signature covers these
-- bytes. session_* is where it says it came from, a hint only. confirmation is the verified step-up login, when one was needed.
CREATE TABLE approval.requests (
    id UUID PRIMARY KEY,
    server_id UUID NOT NULL REFERENCES server.servers (id) ON DELETE CASCADE,
    nonce VARCHAR(64) NOT NULL,
    raw BYTEA NOT NULL,
    username VARCHAR(32) NOT NULL,
    exe TEXT NOT NULL,
    argv JSONB NOT NULL,
    reason TEXT NOT NULL,
    writable_args JSONB NOT NULL,
    session_id UUID,
    session_name TEXT,
    session_check VARCHAR(10) NOT NULL,
    status VARCHAR(20) NOT NULL,
    rule_id UUID REFERENCES approval.rules (id),
    decided_by_id UUID,
    decided_by_name TEXT,
    decided_at TIMESTAMPTZ,
    confirmation JSONB,
    delivered_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    UNIQUE (server_id, nonce)
);
CREATE INDEX idx_requests_pending ON approval.requests (expires_at) WHERE status = 'pending';
CREATE INDEX idx_requests_created_at ON approval.requests (created_at);

-- Settings that every user shares: one row.
CREATE TABLE approval.settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    sudo_confirmation VARCHAR(10) NOT NULL
);
INSERT INTO approval.settings (id, sudo_confirmation) VALUES (1, 'off');

-- +goose Down
DROP SCHEMA approval CASCADE;
