-- +goose Up
CREATE SCHEMA IF NOT EXISTS connection;

-- One row per approval of an AI app by a user. access is what the user gave it; what it
-- may really do is that and what the owner may do now. client_id is the OAuth client
-- that its tokens belong to. A row with revoked_at stays for the history.
CREATE TABLE connection.connections (
    id UUID PRIMARY KEY,
    client_id TEXT NOT NULL,
    app_name TEXT NOT NULL,
    app_host TEXT NOT NULL,
    owner_id UUID NOT NULL,
    owner_name TEXT NOT NULL,
    label TEXT NOT NULL,
    access JSONB NOT NULL,
    chat_account_id UUID,
    last_used_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ
);
CREATE INDEX idx_connections_owner_id ON connection.connections (owner_id) WHERE revoked_at IS NULL;

-- Names of the projects that chats say they are in. They group and never give access.
-- original_name is what the chat sent; name changes only when a user corrects it.
CREATE TABLE connection.projects (
    id UUID PRIMARY KEY,
    app_name TEXT NOT NULL,
    app_host TEXT NOT NULL,
    original_name TEXT NOT NULL,
    name TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    UNIQUE (app_name, app_host, original_name)
);

-- original_* is what the chat sent when it registered, so the same chat finds its row
-- again after a user corrected the label or moved it to another project.
CREATE TABLE connection.chats (
    id UUID PRIMARY KEY,
    connection_id UUID NOT NULL REFERENCES connection.connections (id) ON DELETE CASCADE,
    project_id UUID REFERENCES connection.projects (id) ON DELETE SET NULL,
    original_label TEXT NOT NULL,
    original_project TEXT NOT NULL,
    label TEXT NOT NULL,
    summary TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    last_active_at TIMESTAMPTZ NOT NULL,
    UNIQUE (connection_id, original_project, original_label)
);
CREATE INDEX idx_chats_project_id ON connection.chats (project_id);

-- What an AI asked a person for. object_* is the server, session, or task list. An
-- approved row for a session or a task list is itself the permission; for a server or a
-- folder the access of the connection was extended.
CREATE TABLE connection.access_requests (
    id UUID PRIMARY KEY,
    connection_id UUID NOT NULL REFERENCES connection.connections (id) ON DELETE CASCADE,
    chat_id UUID REFERENCES connection.chats (id) ON DELETE CASCADE,
    kind VARCHAR(20) NOT NULL,
    object_id UUID,
    object_name TEXT,
    folder TEXT,
    reason TEXT NOT NULL,
    status VARCHAR(20) NOT NULL,
    decided_by_id UUID,
    decided_by_name TEXT,
    decided_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_access_requests_connection_id ON connection.access_requests (connection_id, status);

-- +goose Down
DROP SCHEMA connection CASCADE;
