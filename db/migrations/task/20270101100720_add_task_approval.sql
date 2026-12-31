-- +goose Up
-- approval_id is the open question whether the task may use an account that has to be asked
-- for, and approved_account_id the account that a person allowed for it.
ALTER TABLE task.tasks
    ADD COLUMN approval_id UUID,
    ADD COLUMN approved_account_id UUID;

-- +goose Down
ALTER TABLE task.tasks DROP COLUMN approved_account_id, DROP COLUMN approval_id;
