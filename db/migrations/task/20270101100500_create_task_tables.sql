-- +goose Up
CREATE SCHEMA IF NOT EXISTS task;

-- The work that an AI divided into tasks. held means that somebody else than the AI
-- paused the list, so that only a person can go on with it. revision counts the changes.
CREATE TABLE task.lists (
    id UUID PRIMARY KEY,
    connection_id UUID NOT NULL REFERENCES connection.connections (id) ON DELETE CASCADE,
    chat_id UUID NOT NULL REFERENCES connection.chats (id) ON DELETE CASCADE,
    idempotency_key TEXT,
    title TEXT NOT NULL,
    status VARCHAR(20) NOT NULL,
    held BOOLEAN NOT NULL,
    max_parallel INTEGER NOT NULL,
    revision BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    ended_at TIMESTAMPTZ
);
CREATE UNIQUE INDEX uq_lists_idempotency_key ON task.lists (connection_id, idempotency_key);
CREATE INDEX idx_lists_chat_id ON task.lists (chat_id);
CREATE INDEX idx_lists_created_at ON task.lists (created_at);
CREATE INDEX idx_lists_open ON task.lists (created_at) WHERE ended_at IS NULL;

-- One task for one agent. Names of servers and accounts are kept as they were, because
-- both can be deleted. What its agents did is in ai.runs.
CREATE TABLE task.tasks (
    id UUID PRIMARY KEY,
    list_id UUID NOT NULL REFERENCES task.lists (id) ON DELETE CASCADE,
    position INTEGER NOT NULL,
    title TEXT NOT NULL,
    instructions TEXT NOT NULL,
    instructions_file TEXT,
    criteria TEXT NOT NULL,
    check_command TEXT,
    server_id UUID NOT NULL,
    server_name TEXT NOT NULL,
    working_directory TEXT NOT NULL,
    branch TEXT,
    provider VARCHAR(10) NOT NULL,
    account_id UUID NOT NULL,
    account_name TEXT NOT NULL,
    account_reason TEXT NOT NULL,
    backup_account_id UUID,
    backup_account_name TEXT,
    model TEXT NOT NULL,
    model_reason TEXT NOT NULL,
    effort TEXT,
    max_minutes INTEGER NOT NULL,
    depends_on JSONB NOT NULL,
    status VARCHAR(20) NOT NULL,
    waiting_for VARCHAR(20),
    attempt INTEGER NOT NULL,
    ai_retries INTEGER NOT NULL,
    conversation TEXT NOT NULL,
    note TEXT NOT NULL,
    summary TEXT NOT NULL,
    links JSONB NOT NULL,
    error TEXT,
    checked JSONB,
    tried_at TIMESTAMPTZ,
    started_at TIMESTAMPTZ,
    ended_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_tasks_list_id ON task.tasks (list_id, position);
CREATE INDEX idx_tasks_queued ON task.tasks (account_id) WHERE status = 'queued';

-- +goose Down
DROP TABLE task.tasks;
DROP TABLE task.lists;
DROP SCHEMA task;
