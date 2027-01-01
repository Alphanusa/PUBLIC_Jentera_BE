-- +goose Up
-- Names of the skills that the AI chose for the agent of the task.
ALTER TABLE task.tasks ADD COLUMN skills JSONB NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE task.tasks DROP COLUMN skills;
