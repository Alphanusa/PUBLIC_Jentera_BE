-- +goose Up
-- +goose StatementBegin

CREATE SCHEMA IF NOT EXISTS audit;

-- The security audit log: one row per login, sudo, session, account, user, or
-- permission event (action, such as auth.login_failed). actor_id is the user who
-- acted and target_id the user it affected; either is NULL when there is none, such
-- as a failed login with an email no account has. Neither references "user".users,
-- so a row outlives the user. ip, user_agent, and request_id describe the request.
-- details holds what else the event needs (the email tried, the nodes set, ...) and
-- never a password, token, link, or token hash. Rows older than
-- AUDIT_RETENTION_DAYS are deleted by the hourly cleanup.
CREATE TABLE audit.logs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    action VARCHAR(100) NOT NULL,
    actor_id UUID,
    target_id UUID,
    ip TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    request_id TEXT NOT NULL DEFAULT '',
    details JSONB NOT NULL DEFAULT '{}'
);

CREATE INDEX idx_audit_logs_created_at ON audit.logs (created_at);
CREATE INDEX idx_audit_logs_actor_id ON audit.logs (actor_id);
CREATE INDEX idx_audit_logs_target_id ON audit.logs (target_id);
CREATE INDEX idx_audit_logs_action ON audit.logs (action);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS audit.logs;
DROP SCHEMA IF EXISTS audit CASCADE;

-- +goose StatementEnd
