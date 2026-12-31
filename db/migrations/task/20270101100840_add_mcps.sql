-- +goose Up
-- The activity in which the AI made the list, and the MCP servers that the agent of a task
-- may use.
ALTER TABLE task.lists ADD COLUMN activity_id UUID;
ALTER TABLE task.tasks ADD COLUMN mcps JSONB NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE task.tasks DROP COLUMN mcps;
ALTER TABLE task.lists DROP COLUMN activity_id;
