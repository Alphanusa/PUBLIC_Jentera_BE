-- What the server got after 00001: who added a server, whether a computer connects with its
-- agent, and the sessions and agents of AI.
--
-- +goose Up
ALTER TABLE server_servers ADD COLUMN agent BOOLEAN NOT NULL DEFAULT FALSE;
UPDATE server_servers SET agent = TRUE WHERE platform = 'windows';
ALTER TABLE server_servers ADD COLUMN created_by_id TEXT;
ALTER TABLE server_servers ADD COLUMN created_by_name TEXT;

-- One row per approval of an AI app by a user. access is what the user gave it; what it
-- may really do is that and what the owner may do now. client_id is the OAuth client
-- that its tokens belong to. A row with revoked_at stays for the history.
CREATE TABLE connection_connections (
    id TEXT PRIMARY KEY,
    client_id TEXT NOT NULL,
    app_name TEXT NOT NULL,
    app_host TEXT NOT NULL,
    owner_id TEXT NOT NULL,
    owner_name TEXT NOT NULL,
    label TEXT NOT NULL,
    access TEXT NOT NULL,
    chat_account_id TEXT,
    last_used_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL,
    revoked_at TIMESTAMP
);
CREATE INDEX idx_connections_owner_id ON connection_connections (owner_id) WHERE revoked_at IS NULL;

-- Names of the projects that chats say they are in. They group and never give access.
-- original_name is what the chat sent; name changes only when a user corrects it.
CREATE TABLE connection_projects (
    id TEXT PRIMARY KEY,
    app_name TEXT NOT NULL,
    app_host TEXT NOT NULL,
    original_name TEXT NOT NULL,
    name TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL,
    UNIQUE (app_name, app_host, original_name)
);

-- original_* is what the chat sent when it registered, so the same chat finds its row
-- again after a user corrected the label or moved it to another project.
CREATE TABLE connection_chats (
    id TEXT PRIMARY KEY,
    connection_id TEXT NOT NULL REFERENCES connection_connections (id) ON DELETE CASCADE,
    project_id TEXT REFERENCES connection_projects (id) ON DELETE SET NULL,
    original_label TEXT NOT NULL,
    original_project TEXT NOT NULL,
    label TEXT NOT NULL,
    summary TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL,
    last_active_at TIMESTAMP NOT NULL,
    UNIQUE (connection_id, original_project, original_label)
);
CREATE INDEX idx_chats_project_id ON connection_chats (project_id);

-- What an AI asked a person for. object_* is the server, session, or task list. An
-- approved row for a session or a task list is itself the permission; for a server or a
-- folder the access of the connection was extended.
CREATE TABLE connection_access_requests (
    id TEXT PRIMARY KEY,
    connection_id TEXT NOT NULL REFERENCES connection_connections (id) ON DELETE CASCADE,
    chat_id TEXT REFERENCES connection_chats (id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    object_id TEXT,
    object_name TEXT,
    folder TEXT,
    reason TEXT NOT NULL,
    status TEXT NOT NULL,
    decided_by_id TEXT,
    decided_by_name TEXT,
    decided_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL
);
CREATE INDEX idx_access_requests_connection_id ON connection_access_requests (connection_id, status);

ALTER TABLE terminal_sessions ADD COLUMN connection_id TEXT REFERENCES connection_connections (id);
ALTER TABLE terminal_sessions ADD COLUMN chat_id TEXT REFERENCES connection_chats (id) ON DELETE SET NULL;
ALTER TABLE terminal_sessions ADD COLUMN control_kind TEXT;
UPDATE terminal_sessions SET control_kind = 'user' WHERE control_id IS NOT NULL;
CREATE INDEX idx_sessions_connection_id ON terminal_sessions (connection_id);
CREATE INDEX idx_sessions_chat_id ON terminal_sessions (chat_id);

ALTER TABLE approval_requests ADD COLUMN connection_id TEXT;
ALTER TABLE approval_requests ADD COLUMN connection_name TEXT;
ALTER TABLE approval_requests ADD COLUMN chat_id TEXT;
ALTER TABLE approval_requests ADD COLUMN chat_name TEXT;
CREATE INDEX idx_requests_connection_id ON approval_requests (connection_id, created_at);

-- What AI did through a connection. Names of servers and sessions are kept as they were,
-- because both can be deleted.
CREATE TABLE action_actions (
    id TEXT PRIMARY KEY,
    connection_id TEXT NOT NULL REFERENCES connection_connections (id) ON DELETE CASCADE,
    chat_id TEXT REFERENCES connection_chats (id) ON DELETE SET NULL,
    server_id TEXT,
    server_name TEXT,
    session_id TEXT,
    session_name TEXT,
    kind TEXT NOT NULL,
    content TEXT NOT NULL,
    purpose TEXT NOT NULL,
    status TEXT NOT NULL,
    exit_code INTEGER,
    created_at TIMESTAMP NOT NULL,
    finished_at TIMESTAMP
);
CREATE INDEX idx_actions_created_at ON action_actions (created_at);
CREATE INDEX idx_actions_session_id ON action_actions (session_id, created_at);
CREATE INDEX idx_actions_chat_id ON action_actions (chat_id, created_at);
CREATE INDEX idx_actions_running ON action_actions (id) WHERE status = 'running';

-- The Codex and Claude Code accounts that a team uses. Their logins are only on the
-- servers, kept by the official programs. machine_id is set for a login that was on a
-- server already.
CREATE TABLE ai_accounts (
    id TEXT PRIMARY KEY,
    provider TEXT NOT NULL,
    label TEXT NOT NULL,
    email TEXT NOT NULL,
    kind TEXT NOT NULL,
    machine_id TEXT REFERENCES server_servers (id) ON DELETE CASCADE,
    owner_id TEXT,
    owner_name TEXT,
    plan TEXT,
    max_sessions INTEGER NOT NULL,
    models TEXT NOT NULL,
    default_model TEXT,
    limits TEXT,
    created_at TIMESTAMP NOT NULL
);
CREATE UNIQUE INDEX uq_accounts_label ON ai_accounts (provider, lower(label)) WHERE machine_id IS NULL;
CREATE UNIQUE INDEX uq_accounts_machine ON ai_accounts (provider, machine_id) WHERE machine_id IS NOT NULL;

-- An account on a server, with what the official program last said. position is the
-- priority on that server.
CREATE TABLE ai_installs (
    account_id TEXT NOT NULL REFERENCES ai_accounts (id) ON DELETE CASCADE,
    server_id TEXT NOT NULL REFERENCES server_servers (id) ON DELETE CASCADE,
    enabled BOOLEAN NOT NULL,
    position INTEGER NOT NULL,
    status TEXT NOT NULL,
    email TEXT,
    method TEXT,
    expires_at TIMESTAMP,
    key_last4 TEXT,
    installed_by_id TEXT,
    installed_by_name TEXT,
    installed_at TIMESTAMP,
    checked_at TIMESTAMP,
    PRIMARY KEY (account_id, server_id)
);
CREATE INDEX idx_installs_server_id ON ai_installs (server_id, position);

-- The official programs found on a server. An empty path means that it is not there.
CREATE TABLE ai_programs (
    server_id TEXT NOT NULL REFERENCES server_servers (id) ON DELETE CASCADE,
    provider TEXT NOT NULL,
    path TEXT NOT NULL,
    version TEXT NOT NULL,
    home TEXT NOT NULL,
    models TEXT,
    models_at TIMESTAMP,
    checked_at TIMESTAMP NOT NULL,
    PRIMARY KEY (server_id, provider)
);

-- One Codex or Claude Code in a terminal session. Names are kept as they were.
CREATE TABLE ai_runs (
    id TEXT PRIMARY KEY,
    session_id TEXT,
    session_name TEXT NOT NULL,
    server_id TEXT NOT NULL,
    server_name TEXT NOT NULL,
    provider TEXT NOT NULL,
    account_id TEXT NOT NULL,
    account_label TEXT NOT NULL,
    model TEXT NOT NULL,
    model_used TEXT,
    effort TEXT,
    state TEXT NOT NULL,
    state_at TIMESTAMP NOT NULL,
    connection_id TEXT,
    chat_id TEXT,
    chat_name TEXT,
    task_id TEXT,
    task_title TEXT,
    started_by_id TEXT NOT NULL,
    started_by_name TEXT NOT NULL,
    conversation TEXT NOT NULL,
    folder TEXT NOT NULL,
    message TEXT NOT NULL,
    problem TEXT,
    turns INTEGER NOT NULL,
    input_tokens INTEGER,
    output_tokens INTEGER,
    cached_tokens INTEGER,
    cost_usd REAL,
    measured_at TIMESTAMP,
    read_bytes INTEGER NOT NULL,
    exit_code INTEGER,
    started_at TIMESTAMP NOT NULL,
    ended_at TIMESTAMP
);
CREATE INDEX idx_runs_started_at ON ai_runs (started_at);
CREATE INDEX idx_runs_session_id ON ai_runs (session_id);
CREATE INDEX idx_runs_account_id ON ai_runs (account_id, started_at);
CREATE INDEX idx_runs_active ON ai_runs (server_id) WHERE ended_at IS NULL;
