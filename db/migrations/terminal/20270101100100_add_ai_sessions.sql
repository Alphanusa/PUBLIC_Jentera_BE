-- +goose Up
-- connection_id is the AI connection that opened the session, NULL for one of a person.
-- chat_id is the chat that works in it now, which can be of another connection after a
-- handover. control_kind says whether control_id is a user or a chat.
ALTER TABLE terminal.sessions
    ADD COLUMN connection_id UUID REFERENCES connection.connections (id),
    ADD COLUMN chat_id UUID REFERENCES connection.chats (id) ON DELETE SET NULL,
    ADD COLUMN control_kind VARCHAR(10);
UPDATE terminal.sessions SET control_kind = 'user' WHERE control_id IS NOT NULL;
CREATE INDEX idx_sessions_connection_id ON terminal.sessions (connection_id);
CREATE INDEX idx_sessions_chat_id ON terminal.sessions (chat_id);

-- +goose Down
ALTER TABLE terminal.sessions DROP COLUMN control_kind, DROP COLUMN chat_id, DROP COLUMN connection_id;
