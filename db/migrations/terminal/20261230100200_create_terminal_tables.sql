-- +goose Up
CREATE SCHEMA IF NOT EXISTS terminal;

-- control_* is who may type; NULL when nobody holds control. login_id and boot_id are
-- the kernel number of the SSH login that started the terminal and the boot it counts
-- from, to check where a sudo request came from.
CREATE TABLE terminal.sessions (
    id UUID PRIMARY KEY,
    server_id UUID NOT NULL REFERENCES server.servers (id) ON DELETE CASCADE,
    name VARCHAR(100) NOT NULL,
    purpose VARCHAR(5000) NOT NULL,
    working_directory VARCHAR(4096) NOT NULL,
    persistent BOOLEAN NOT NULL,
    status VARCHAR(20) NOT NULL,
    ended_reason VARCHAR(20),
    cols INTEGER NOT NULL,
    rows INTEGER NOT NULL,
    login_id TEXT,
    boot_id TEXT,
    control_id UUID,
    control_name TEXT,
    control_since TIMESTAMPTZ,
    created_by_id UUID NOT NULL,
    created_by_name TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    last_activity_at TIMESTAMPTZ NOT NULL,
    ended_at TIMESTAMPTZ
);
CREATE INDEX idx_sessions_server_id ON terminal.sessions (server_id);
CREATE INDEX idx_sessions_created_at ON terminal.sessions (created_at);

-- +goose Down
DROP SCHEMA terminal CASCADE;
