-- +goose Up
-- The activity that a run works for, the MCP servers of the hub that it may use, and the
-- hash of the token that opens them for as long as it runs.
ALTER TABLE ai.runs
    ADD COLUMN activity_id UUID,
    ADD COLUMN mcps JSONB NOT NULL DEFAULT '[]',
    ADD COLUMN mcp_token_hash BYTEA;
CREATE UNIQUE INDEX uq_runs_mcp_token_hash ON ai.runs (mcp_token_hash);
CREATE INDEX idx_runs_activity_id ON ai.runs (activity_id) WHERE activity_id IS NOT NULL;

-- +goose Down
DROP INDEX ai.idx_runs_activity_id;
DROP INDEX ai.uq_runs_mcp_token_hash;
ALTER TABLE ai.runs DROP COLUMN mcp_token_hash, DROP COLUMN mcps, DROP COLUMN activity_id;
