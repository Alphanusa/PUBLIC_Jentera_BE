-- Notes on AI accounts, accounts to ask for first, and accounts that a computer manages.
--
-- +goose Up
ALTER TABLE ai_accounts ADD COLUMN note TEXT NOT NULL DEFAULT '';
ALTER TABLE ai_accounts ADD COLUMN ask_first BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE ai_accounts ADD COLUMN profile_id TEXT;
DROP INDEX uq_accounts_machine;
CREATE UNIQUE INDEX uq_accounts_machine ON ai_accounts (provider, machine_id) WHERE kind = 'builtin';
CREATE UNIQUE INDEX uq_accounts_profile ON ai_accounts (machine_id, profile_id);

ALTER TABLE connection_access_requests ADD COLUMN server_id TEXT;
ALTER TABLE connection_access_requests ADD COLUMN server_name TEXT;
ALTER TABLE connection_access_requests ADD COLUMN task_id TEXT;
ALTER TABLE connection_access_requests ADD COLUMN task_title TEXT;

ALTER TABLE task_tasks ADD COLUMN approval_id TEXT;
ALTER TABLE task_tasks ADD COLUMN approved_account_id TEXT;
