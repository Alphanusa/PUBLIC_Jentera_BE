-- +goose Up
CREATE SCHEMA IF NOT EXISTS audit;

-- Who did what, where, and how it ended. The names are those at the time, and
-- nothing is a foreign key, so a row outlives the user, server, and session.
-- actor_* is NULL when Jentera itself or an unknown user acted. details never holds
-- a password, token, link, key, or terminal output. Rows older than
-- AUDIT_RETENTION_DAYS are deleted every hour.
CREATE TABLE audit.logs (
    id UUID PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL,
    action VARCHAR(100) NOT NULL,
    outcome VARCHAR(10) NOT NULL,
    actor_id UUID,
    actor_name TEXT,
    server_id UUID,
    server_name TEXT,
    session_id UUID,
    session_name TEXT,
    ip TEXT NOT NULL,
    user_agent TEXT NOT NULL,
    request_id TEXT NOT NULL,
    details JSONB NOT NULL
);
CREATE INDEX idx_audit_logs_created_at ON audit.logs (created_at);
CREATE INDEX idx_audit_logs_actor_id ON audit.logs (actor_id);
CREATE INDEX idx_audit_logs_server_id ON audit.logs (server_id);
CREATE INDEX idx_audit_logs_session_id ON audit.logs (session_id);

-- +goose Down
DROP SCHEMA audit CASCADE;
