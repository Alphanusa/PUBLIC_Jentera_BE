-- Answers about a tool of an MCP server that are for the whole chat.
--
-- +goose Up
ALTER TABLE connection_access_requests ADD COLUMN for_chat BOOLEAN NOT NULL DEFAULT FALSE;
CREATE INDEX idx_access_requests_for_chat ON connection_access_requests (chat_id) WHERE for_chat;
