-- +goose Up
-- Whether the answer about a tool of an MCP server is for everything that the chat and its
-- agents do with that tool, not only for the one call.
ALTER TABLE connection.access_requests ADD COLUMN for_chat BOOLEAN NOT NULL DEFAULT FALSE;
CREATE INDEX idx_access_requests_for_chat ON connection.access_requests (chat_id) WHERE for_chat;

-- +goose Down
DROP INDEX connection.idx_access_requests_for_chat;
ALTER TABLE connection.access_requests DROP COLUMN for_chat;
