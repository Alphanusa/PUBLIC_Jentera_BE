-- +goose Up
-- A notice stays after its end, for the history. replaced_at: it was over before the chat
-- asked for it. confirmed_at: the chat went on with other work after it was told. again: it
-- was told a second time, because nothing showed that the first answer arrived.
ALTER TABLE wake.notices
    ADD COLUMN seen_at TIMESTAMPTZ,
    ADD COLUMN confirmed_at TIMESTAMPTZ,
    ADD COLUMN replaced_at TIMESTAMPTZ,
    ADD COLUMN again BOOLEAN NOT NULL DEFAULT false;
UPDATE wake.notices SET seen_at = created_at, confirmed_at = created_at WHERE seen_by IS NOT NULL;
CREATE INDEX idx_notices_object_id ON wake.notices (object_id, created_at);
CREATE INDEX idx_notices_connection_id ON wake.notices (connection_id, created_at);

-- How often the app took the delivery while the chat did nothing with it.
ALTER TABLE wake.deliveries ADD COLUMN accepted INTEGER NOT NULL DEFAULT 0;

-- What happened with a notice, for people.
CREATE TABLE wake.history (
    id UUID PRIMARY KEY,
    notice_id UUID NOT NULL REFERENCES wake.notices (id) ON DELETE CASCADE,
    event VARCHAR(20) NOT NULL,
    detail TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_history_notice_id ON wake.history (notice_id, created_at);

-- +goose Down
DROP TABLE wake.history;
ALTER TABLE wake.deliveries DROP COLUMN accepted;
DROP INDEX wake.idx_notices_connection_id;
DROP INDEX wake.idx_notices_object_id;
ALTER TABLE wake.notices DROP COLUMN again, DROP COLUMN replaced_at, DROP COLUMN confirmed_at, DROP COLUMN seen_at;
