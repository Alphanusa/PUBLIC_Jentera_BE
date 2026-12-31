-- +goose Up
-- What the owner says about the use of an account: a note for people and for the AI that
-- leads, and whether that AI has to ask every time. profile_id is set for an account that
-- the computer machine_id manages itself, and is then the name of its folder there.
ALTER TABLE ai.accounts
    ADD COLUMN note TEXT NOT NULL DEFAULT '',
    ADD COLUMN ask_first BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN profile_id UUID;
DROP INDEX ai.uq_accounts_machine;
CREATE UNIQUE INDEX uq_accounts_machine ON ai.accounts (provider, machine_id) WHERE kind = 'builtin';
CREATE UNIQUE INDEX uq_accounts_profile ON ai.accounts (machine_id, profile_id);

-- +goose Down
DELETE FROM ai.accounts WHERE machine_id IS NOT NULL AND kind <> 'builtin';
DROP INDEX ai.uq_accounts_profile;
DROP INDEX ai.uq_accounts_machine;
CREATE UNIQUE INDEX uq_accounts_machine ON ai.accounts (provider, machine_id) WHERE machine_id IS NOT NULL;
ALTER TABLE ai.accounts DROP COLUMN profile_id, DROP COLUMN ask_first, DROP COLUMN note;
