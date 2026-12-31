-- What AI does by purpose and step, and MCP servers that Jentera uses for the AI.
--
-- +goose Up
CREATE TABLE audit_activities (
    id TEXT PRIMARY KEY,
    purpose TEXT NOT NULL,
    actor_id TEXT NOT NULL,
    actor_name TEXT NOT NULL,
    connection_id TEXT NOT NULL,
    connection_name TEXT NOT NULL,
    chat_id TEXT,
    chat_name TEXT,
    provider TEXT,
    session_id TEXT,
    session_name TEXT,
    task_id TEXT,
    task_title TEXT,
    parent_id TEXT REFERENCES audit_activities (id) ON DELETE SET NULL,
    step_id TEXT,
    started_at TIMESTAMP NOT NULL,
    last_at TIMESTAMP NOT NULL,
    ended_at TIMESTAMP
);
CREATE INDEX idx_activities_started_at ON audit_activities (started_at);
CREATE INDEX idx_activities_last_at ON audit_activities (last_at);
CREATE INDEX idx_activities_chat_id ON audit_activities (chat_id, started_at);
CREATE INDEX idx_activities_parent_id ON audit_activities (parent_id);

CREATE TABLE audit_steps (
    id TEXT PRIMARY KEY,
    activity_id TEXT NOT NULL REFERENCES audit_activities (id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    started_at TIMESTAMP NOT NULL
);
CREATE UNIQUE INDEX uq_steps_name ON audit_steps (activity_id, lower(name));

CREATE TABLE audit_counts (
    activity_id TEXT NOT NULL REFERENCES audit_activities (id) ON DELETE CASCADE,
    key TEXT NOT NULL,
    step_id TEXT,
    action TEXT NOT NULL,
    server_id TEXT,
    server_name TEXT,
    mcp_id TEXT,
    mcp_name TEXT,
    total INTEGER NOT NULL,
    failed INTEGER NOT NULL,
    notable INTEGER NOT NULL,
    PRIMARY KEY (activity_id, key)
);

ALTER TABLE audit_logs ADD COLUMN activity_id TEXT;
ALTER TABLE audit_logs ADD COLUMN step_id TEXT;
ALTER TABLE audit_logs ADD COLUMN notable BOOLEAN NOT NULL DEFAULT FALSE;
CREATE INDEX idx_audit_logs_activity_id ON audit_logs (activity_id, created_at) WHERE activity_id IS NOT NULL;

ALTER TABLE approval_requests ADD COLUMN activity_id TEXT;
ALTER TABLE approval_requests ADD COLUMN step_id TEXT;

ALTER TABLE connection_access_requests ADD COLUMN activity_id TEXT;
ALTER TABLE connection_access_requests ADD COLUMN step_id TEXT;
ALTER TABLE connection_access_requests ADD COLUMN tool TEXT;
ALTER TABLE connection_access_requests ADD COLUMN arguments TEXT;
ALTER TABLE connection_access_requests ADD COLUMN session_id TEXT;
ALTER TABLE connection_access_requests ADD COLUMN session_name TEXT;
CREATE INDEX idx_access_requests_session_id ON connection_access_requests (session_id) WHERE session_id IS NOT NULL;

ALTER TABLE ai_runs ADD COLUMN activity_id TEXT;
ALTER TABLE ai_runs ADD COLUMN mcps TEXT NOT NULL DEFAULT '[]';
ALTER TABLE ai_runs ADD COLUMN mcp_token_hash BLOB;
CREATE UNIQUE INDEX uq_runs_mcp_token_hash ON ai_runs (mcp_token_hash);
CREATE INDEX idx_runs_activity_id ON ai_runs (activity_id) WHERE activity_id IS NOT NULL;

ALTER TABLE task_lists ADD COLUMN activity_id TEXT;
ALTER TABLE task_tasks ADD COLUMN mcps TEXT NOT NULL DEFAULT '[]';

CREATE TABLE mcphub_servers (
    id TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL,
    owner_name TEXT NOT NULL,
    name TEXT NOT NULL,
    slug TEXT NOT NULL,
    url TEXT NOT NULL,
    note TEXT NOT NULL,
    auth TEXT NOT NULL,
    secret BLOB,
    status TEXT NOT NULL,
    problem TEXT,
    checked_at TIMESTAMP,
    instructions TEXT NOT NULL,
    tools TEXT NOT NULL,
    changing TEXT NOT NULL,
    rules TEXT NOT NULL,
    call_limit INTEGER,
    restore_points BOOLEAN NOT NULL,
    created_at TIMESTAMP NOT NULL,
    UNIQUE (owner_id, slug)
);
