-- +goose Up
CREATE SCHEMA IF NOT EXISTS recording;

-- The output of terminals in parts, compressed and then encrypted with SECRET_KEY: it can
-- show secrets. Ids are in the order of time.
CREATE TABLE recording.chunks (
    id UUID PRIMARY KEY,
    session_id UUID NOT NULL REFERENCES terminal.sessions (id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL,
    data BYTEA NOT NULL
);
CREATE INDEX idx_chunks_session_id ON recording.chunks (session_id, id);
CREATE INDEX idx_chunks_created_at ON recording.chunks (created_at);

-- One row. 0 days: nothing is recorded.
CREATE TABLE recording.settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    days INTEGER NOT NULL
);
INSERT INTO recording.settings (id, days) VALUES (1, 7);

ALTER TABLE terminal.sessions ADD COLUMN recording BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE terminal.sessions DROP COLUMN recording;
DROP SCHEMA recording CASCADE;
