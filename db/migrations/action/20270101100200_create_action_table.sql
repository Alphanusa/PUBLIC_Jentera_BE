-- +goose Up
CREATE SCHEMA IF NOT EXISTS action;

-- What AI did through a connection. Names of servers and sessions are kept as they were,
-- because both can be deleted.
CREATE TABLE action.actions (
    id UUID PRIMARY KEY,
    connection_id UUID NOT NULL REFERENCES connection.connections (id) ON DELETE CASCADE,
    chat_id UUID REFERENCES connection.chats (id) ON DELETE SET NULL,
    server_id UUID,
    server_name TEXT,
    session_id UUID,
    session_name TEXT,
    kind VARCHAR(20) NOT NULL,
    content TEXT NOT NULL,
    purpose TEXT NOT NULL,
    status VARCHAR(20) NOT NULL,
    exit_code INTEGER,
    created_at TIMESTAMPTZ NOT NULL,
    finished_at TIMESTAMPTZ
);
CREATE INDEX idx_actions_created_at ON action.actions (created_at);
CREATE INDEX idx_actions_session_id ON action.actions (session_id, created_at);
CREATE INDEX idx_actions_chat_id ON action.actions (chat_id, created_at);
CREATE INDEX idx_actions_running ON action.actions (id) WHERE status = 'running';

-- +goose Down
DROP TABLE action.actions;
DROP SCHEMA action;
