-- +goose Up
-- What an AI does, by the purpose that it gave: an activity has steps, and the entries of
-- the log belong to a step. The names are those at the time, and nothing outside this
-- schema is a foreign key. provider is set for the work of an agent that the chat started
-- (codex or claude); its parent is what the chat itself was doing. step_id is the step
-- that goes on now.
CREATE TABLE audit.activities (
    id UUID PRIMARY KEY,
    purpose TEXT NOT NULL,
    actor_id UUID NOT NULL,
    actor_name TEXT NOT NULL,
    connection_id UUID NOT NULL,
    connection_name TEXT NOT NULL,
    chat_id UUID,
    chat_name TEXT,
    provider VARCHAR(10),
    session_id UUID,
    session_name TEXT,
    task_id UUID,
    task_title TEXT,
    parent_id UUID REFERENCES audit.activities (id) ON DELETE SET NULL,
    step_id UUID,
    started_at TIMESTAMPTZ NOT NULL,
    last_at TIMESTAMPTZ NOT NULL,
    ended_at TIMESTAMPTZ
);
CREATE INDEX idx_activities_started_at ON audit.activities (started_at);
CREATE INDEX idx_activities_last_at ON audit.activities (last_at);
CREATE INDEX idx_activities_chat_id ON audit.activities (chat_id, started_at);
CREATE INDEX idx_activities_parent_id ON audit.activities (parent_id);

CREATE TABLE audit.steps (
    id UUID PRIMARY KEY,
    activity_id UUID NOT NULL REFERENCES audit.activities (id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX uq_steps_name ON audit.steps (activity_id, lower(name));

-- How often an activity did the same thing. It stays when the entries behind it are
-- deleted after AUDIT_DETAIL_DAYS. key is the step, action, server, and MCP in one text,
-- because three of them can be NULL.
CREATE TABLE audit.counts (
    activity_id UUID NOT NULL REFERENCES audit.activities (id) ON DELETE CASCADE,
    key TEXT NOT NULL,
    step_id UUID,
    action VARCHAR(100) NOT NULL,
    server_id UUID,
    server_name TEXT,
    mcp_id UUID,
    mcp_name TEXT,
    total INTEGER NOT NULL,
    failed INTEGER NOT NULL,
    notable INTEGER NOT NULL,
    PRIMARY KEY (activity_id, key)
);

-- notable is what a person should see by itself: it failed, deleted something, or needed
-- a permission.
ALTER TABLE audit.logs
    ADD COLUMN activity_id UUID,
    ADD COLUMN step_id UUID,
    ADD COLUMN notable BOOLEAN NOT NULL DEFAULT FALSE;
CREATE INDEX idx_audit_logs_activity_id ON audit.logs (activity_id, created_at) WHERE activity_id IS NOT NULL;

-- +goose Down
DROP INDEX audit.idx_audit_logs_activity_id;
ALTER TABLE audit.logs DROP COLUMN notable, DROP COLUMN step_id, DROP COLUMN activity_id;
DROP TABLE audit.counts;
DROP TABLE audit.steps;
DROP TABLE audit.activities;
