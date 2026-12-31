-- +goose Up
-- What the AI was doing when it asked, and what it wants of an MCP server of the hub,
-- which is then the object: the use of the server, one call of a tool with exactly these
-- arguments, or to go on after it was paused. session_* is the agent that asks.
ALTER TABLE connection.access_requests
    ADD COLUMN activity_id UUID,
    ADD COLUMN step_id UUID,
    ADD COLUMN tool TEXT,
    ADD COLUMN arguments TEXT,
    ADD COLUMN session_id UUID,
    ADD COLUMN session_name TEXT;
CREATE INDEX idx_access_requests_session_id ON connection.access_requests (session_id) WHERE session_id IS NOT NULL;

-- +goose Down
DELETE FROM connection.access_requests WHERE kind IN ('mcp', 'mcp_call', 'mcp_pause');
DROP INDEX connection.idx_access_requests_session_id;
ALTER TABLE connection.access_requests DROP COLUMN session_name, DROP COLUMN session_id, DROP COLUMN arguments, DROP COLUMN tool, DROP COLUMN step_id, DROP COLUMN activity_id;
