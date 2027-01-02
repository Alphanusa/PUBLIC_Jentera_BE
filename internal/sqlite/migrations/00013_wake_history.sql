-- What happened with the notices for chats, and which of them a chat has to be told again.
--
-- +goose Up
ALTER TABLE wake_notices ADD COLUMN seen_at TIMESTAMP;
ALTER TABLE wake_notices ADD COLUMN confirmed_at TIMESTAMP;
ALTER TABLE wake_notices ADD COLUMN replaced_at TIMESTAMP;
ALTER TABLE wake_notices ADD COLUMN again BOOLEAN NOT NULL DEFAULT false;
UPDATE wake_notices SET seen_at = created_at, confirmed_at = created_at WHERE seen_by IS NOT NULL;
CREATE INDEX idx_notices_object_id ON wake_notices (object_id, created_at);
CREATE INDEX idx_notices_connection_id ON wake_notices (connection_id, created_at);

ALTER TABLE wake_deliveries ADD COLUMN accepted INTEGER NOT NULL DEFAULT 0;

CREATE TABLE wake_history (
    id TEXT PRIMARY KEY,
    notice_id TEXT NOT NULL REFERENCES wake_notices (id) ON DELETE CASCADE,
    event TEXT NOT NULL,
    detail TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL
);
CREATE INDEX idx_history_notice_id ON wake_history (notice_id, created_at);
