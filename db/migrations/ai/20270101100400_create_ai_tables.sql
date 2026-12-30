-- +goose Up
CREATE SCHEMA IF NOT EXISTS ai;

-- The Codex and Claude Code accounts that a team uses. Their logins are only on the
-- servers, kept by the official programs. machine_id is set for a login that was on a
-- server already.
CREATE TABLE ai.accounts (
    id UUID PRIMARY KEY,
    provider VARCHAR(10) NOT NULL,
    label TEXT NOT NULL,
    email TEXT NOT NULL,
    kind VARCHAR(20) NOT NULL,
    machine_id UUID REFERENCES server.servers (id) ON DELETE CASCADE,
    owner_id UUID,
    owner_name TEXT,
    plan TEXT,
    max_sessions INTEGER NOT NULL,
    models JSONB NOT NULL,
    default_model TEXT,
    limits JSONB,
    created_at TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX uq_accounts_label ON ai.accounts (provider, lower(label)) WHERE machine_id IS NULL;
CREATE UNIQUE INDEX uq_accounts_machine ON ai.accounts (provider, machine_id) WHERE machine_id IS NOT NULL;

-- An account on a server, with what the official program last said. position is the
-- priority on that server.
CREATE TABLE ai.installs (
    account_id UUID NOT NULL REFERENCES ai.accounts (id) ON DELETE CASCADE,
    server_id UUID NOT NULL REFERENCES server.servers (id) ON DELETE CASCADE,
    enabled BOOLEAN NOT NULL,
    position INTEGER NOT NULL,
    status VARCHAR(20) NOT NULL,
    email TEXT,
    method VARCHAR(10),
    expires_at TIMESTAMPTZ,
    key_last4 VARCHAR(4),
    installed_by_id UUID,
    installed_by_name TEXT,
    installed_at TIMESTAMPTZ,
    checked_at TIMESTAMPTZ,
    PRIMARY KEY (account_id, server_id)
);
CREATE INDEX idx_installs_server_id ON ai.installs (server_id, position);

-- The official programs found on a server. An empty path means that it is not there.
CREATE TABLE ai.programs (
    server_id UUID NOT NULL REFERENCES server.servers (id) ON DELETE CASCADE,
    provider VARCHAR(10) NOT NULL,
    path TEXT NOT NULL,
    version TEXT NOT NULL,
    home TEXT NOT NULL,
    models JSONB,
    models_at TIMESTAMPTZ,
    checked_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (server_id, provider)
);

-- One Codex or Claude Code in a terminal session. Names are kept as they were.
CREATE TABLE ai.runs (
    id UUID PRIMARY KEY,
    session_id UUID,
    session_name TEXT NOT NULL,
    server_id UUID NOT NULL,
    server_name TEXT NOT NULL,
    provider VARCHAR(10) NOT NULL,
    account_id UUID NOT NULL,
    account_label TEXT NOT NULL,
    model TEXT NOT NULL,
    model_used TEXT,
    effort TEXT,
    state VARCHAR(20) NOT NULL,
    state_at TIMESTAMPTZ NOT NULL,
    connection_id UUID,
    chat_id UUID,
    chat_name TEXT,
    task_id UUID,
    task_title TEXT,
    started_by_id UUID NOT NULL,
    started_by_name TEXT NOT NULL,
    conversation TEXT NOT NULL,
    folder TEXT NOT NULL,
    message TEXT NOT NULL,
    problem TEXT,
    turns INTEGER NOT NULL,
    input_tokens BIGINT,
    output_tokens BIGINT,
    cached_tokens BIGINT,
    cost_usd DOUBLE PRECISION,
    measured_at TIMESTAMPTZ,
    read_bytes BIGINT NOT NULL,
    exit_code INTEGER,
    started_at TIMESTAMPTZ NOT NULL,
    ended_at TIMESTAMPTZ
);
CREATE INDEX idx_runs_started_at ON ai.runs (started_at);
CREATE INDEX idx_runs_session_id ON ai.runs (session_id);
CREATE INDEX idx_runs_account_id ON ai.runs (account_id, started_at);
CREATE INDEX idx_runs_task_id ON ai.runs (task_id) WHERE task_id IS NOT NULL;
CREATE INDEX idx_runs_active ON ai.runs (server_id) WHERE ended_at IS NULL;

-- +goose Down
DROP TABLE ai.runs;
DROP TABLE ai.programs;
DROP TABLE ai.installs;
DROP TABLE ai.accounts;
DROP SCHEMA ai;
