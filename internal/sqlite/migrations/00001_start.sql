-- The tables of db/migrations for the Local workspace, whose database is SQLite. A table
-- there named schema.table is schema_table here (see translate), and there are no logins.
-- TestSameTables compares the two, so a change over there needs one here as well.
--
-- +goose Up
CREATE TABLE server_servers (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    host TEXT NOT NULL,
    port INTEGER NOT NULL,
    username TEXT NOT NULL,
    environment TEXT NOT NULL,
    tags TEXT NOT NULL,
    description TEXT NOT NULL,
    enabled BOOLEAN NOT NULL,
    login_key BLOB NOT NULL,
    permit_key BLOB NOT NULL,
    host_key TEXT,
    agent_version TEXT,
    sudo TEXT NOT NULL,
    sudo_held_reason TEXT,
    readiness TEXT,
    platform TEXT NOT NULL,
    agent BOOLEAN NOT NULL,
    last_connected_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL
);

CREATE TABLE server_enrollments (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL REFERENCES server_servers (id) ON DELETE CASCADE,
    token_hash BLOB NOT NULL UNIQUE,
    created_at TIMESTAMP NOT NULL,
    expires_at TIMESTAMP NOT NULL,
    used_at TIMESTAMP
);
CREATE INDEX idx_enrollments_server_id ON server_enrollments (server_id, created_at);

-- Its one row is added when the database is made, because SQLite can not make a UUID.
CREATE TABLE server_installation (
    id TEXT PRIMARY KEY,
    single BOOLEAN NOT NULL DEFAULT TRUE UNIQUE CHECK (single)
);

CREATE TABLE terminal_sessions (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL REFERENCES server_servers (id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    purpose TEXT NOT NULL,
    working_directory TEXT NOT NULL,
    persistent BOOLEAN NOT NULL,
    status TEXT NOT NULL,
    ended_reason TEXT,
    cols INTEGER NOT NULL,
    rows INTEGER NOT NULL,
    login_id TEXT,
    boot_id TEXT,
    control_id TEXT,
    control_name TEXT,
    control_since TIMESTAMP,
    control_local BOOLEAN NOT NULL,
    recording BOOLEAN NOT NULL,
    created_by_id TEXT NOT NULL,
    created_by_name TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL,
    last_activity_at TIMESTAMP NOT NULL,
    ended_at TIMESTAMP
);
CREATE INDEX idx_sessions_server_id ON terminal_sessions (server_id);
CREATE INDEX idx_sessions_created_at ON terminal_sessions (created_at);

CREATE TABLE approval_rules (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL REFERENCES server_servers (id) ON DELETE CASCADE,
    exe TEXT NOT NULL,
    argv TEXT NOT NULL,
    created_by_id TEXT NOT NULL,
    created_by_name TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL,
    revoked_at TIMESTAMP
);
CREATE INDEX idx_rules_server_id ON approval_rules (server_id);

CREATE TABLE approval_requests (
    id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL REFERENCES server_servers (id) ON DELETE CASCADE,
    nonce TEXT NOT NULL,
    raw BLOB NOT NULL,
    username TEXT NOT NULL,
    exe TEXT NOT NULL,
    argv TEXT NOT NULL,
    reason TEXT NOT NULL,
    writable_args TEXT NOT NULL,
    session_id TEXT,
    session_name TEXT,
    session_check TEXT NOT NULL,
    status TEXT NOT NULL,
    rule_id TEXT REFERENCES approval_rules (id),
    decided_by_id TEXT,
    decided_by_name TEXT,
    decided_at TIMESTAMP,
    confirmation TEXT,
    delivered_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL,
    expires_at TIMESTAMP NOT NULL,
    UNIQUE (server_id, nonce)
);
CREATE INDEX idx_requests_pending ON approval_requests (expires_at) WHERE status = 'pending';
CREATE INDEX idx_requests_created_at ON approval_requests (created_at);

CREATE TABLE approval_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    sudo_confirmation TEXT NOT NULL
);
INSERT INTO approval_settings (id, sudo_confirmation) VALUES (1, 'off');

CREATE TABLE recording_chunks (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES terminal_sessions (id) ON DELETE CASCADE,
    created_at TIMESTAMP NOT NULL,
    data BLOB NOT NULL
);
CREATE INDEX idx_chunks_session_id ON recording_chunks (session_id, id);
CREATE INDEX idx_chunks_created_at ON recording_chunks (created_at);

CREATE TABLE recording_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    days INTEGER NOT NULL
);
INSERT INTO recording_settings (id, days) VALUES (1, 7);

CREATE TABLE audit_logs (
    id TEXT PRIMARY KEY,
    created_at TIMESTAMP NOT NULL,
    action TEXT NOT NULL,
    outcome TEXT NOT NULL,
    actor_id TEXT,
    actor_name TEXT,
    server_id TEXT,
    server_name TEXT,
    session_id TEXT,
    session_name TEXT,
    ip TEXT NOT NULL,
    user_agent TEXT NOT NULL,
    request_id TEXT NOT NULL,
    details TEXT NOT NULL
);
CREATE INDEX idx_audit_logs_created_at ON audit_logs (created_at);
CREATE INDEX idx_audit_logs_actor_id ON audit_logs (actor_id);
CREATE INDEX idx_audit_logs_server_id ON audit_logs (server_id);
CREATE INDEX idx_audit_logs_session_id ON audit_logs (session_id);

CREATE TABLE emergency_state (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    stopped BOOLEAN NOT NULL,
    by_id TEXT,
    by_name TEXT,
    at TIMESTAMP,
    note TEXT NOT NULL
);
INSERT INTO emergency_state (id, stopped, note) VALUES (1, FALSE, '');

-- +goose Down
DROP TABLE emergency_state;
DROP TABLE audit_logs;
DROP TABLE recording_settings;
DROP TABLE recording_chunks;
DROP TABLE approval_settings;
DROP TABLE approval_requests;
DROP TABLE approval_rules;
DROP TABLE terminal_sessions;
DROP TABLE server_installation;
DROP TABLE server_enrollments;
DROP TABLE server_servers;
