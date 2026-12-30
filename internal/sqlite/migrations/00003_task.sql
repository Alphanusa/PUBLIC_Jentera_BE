-- The task lists of AI.
--
-- +goose Up
-- The work that an AI divided into tasks. held means that somebody else than the AI
-- paused the list, so that only a person can go on with it. revision counts the changes.
CREATE TABLE task_lists (
    id TEXT PRIMARY KEY,
    connection_id TEXT NOT NULL REFERENCES connection_connections (id) ON DELETE CASCADE,
    chat_id TEXT NOT NULL REFERENCES connection_chats (id) ON DELETE CASCADE,
    idempotency_key TEXT,
    title TEXT NOT NULL,
    status TEXT NOT NULL,
    held BOOLEAN NOT NULL,
    max_parallel INTEGER NOT NULL,
    revision INTEGER NOT NULL,
    created_at TIMESTAMP NOT NULL,
    ended_at TIMESTAMP
);
CREATE UNIQUE INDEX uq_lists_idempotency_key ON task_lists (connection_id, idempotency_key);
CREATE INDEX idx_lists_chat_id ON task_lists (chat_id);
CREATE INDEX idx_lists_created_at ON task_lists (created_at);
CREATE INDEX idx_lists_open ON task_lists (created_at) WHERE ended_at IS NULL;

-- One task for one agent. Names of servers and accounts are kept as they were, because
-- both can be deleted. What its agents did is in ai_runs.
CREATE TABLE task_tasks (
    id TEXT PRIMARY KEY,
    list_id TEXT NOT NULL REFERENCES task_lists (id) ON DELETE CASCADE,
    position INTEGER NOT NULL,
    title TEXT NOT NULL,
    instructions TEXT NOT NULL,
    instructions_file TEXT,
    criteria TEXT NOT NULL,
    check_command TEXT,
    server_id TEXT NOT NULL,
    server_name TEXT NOT NULL,
    working_directory TEXT NOT NULL,
    branch TEXT,
    provider TEXT NOT NULL,
    account_id TEXT NOT NULL,
    account_name TEXT NOT NULL,
    account_reason TEXT NOT NULL,
    backup_account_id TEXT,
    backup_account_name TEXT,
    model TEXT NOT NULL,
    model_reason TEXT NOT NULL,
    effort TEXT,
    max_minutes INTEGER NOT NULL,
    depends_on TEXT NOT NULL,
    status TEXT NOT NULL,
    waiting_for TEXT,
    attempt INTEGER NOT NULL,
    ai_retries INTEGER NOT NULL,
    conversation TEXT NOT NULL,
    note TEXT NOT NULL,
    summary TEXT NOT NULL,
    links TEXT NOT NULL,
    error TEXT,
    checked TEXT,
    tried_at TIMESTAMP,
    started_at TIMESTAMP,
    ended_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL
);
CREATE INDEX idx_tasks_list_id ON task_tasks (list_id, position);
CREATE INDEX idx_tasks_queued ON task_tasks (account_id) WHERE status = 'queued';
