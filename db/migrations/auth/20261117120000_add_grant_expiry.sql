-- +goose Up
-- +goose StatementBegin

-- A user's membership in a group, and a node given to a user directly, can end at
-- expires_at; NULL means permanent. From then on the row has no effect and is not
-- listed, but it stays in the table until the user's list is replaced.
ALTER TABLE auth.user_groups ADD COLUMN expires_at TIMESTAMPTZ;
ALTER TABLE auth.user_permissions ADD COLUMN expires_at TIMESTAMPTZ;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- Without the column every remaining row becomes permanent. Expired nodes and
-- expiring allows are removed, so no node is granted for longer than intended.
-- An active expiring deny is kept and becomes permanent: removing it would bring
-- back, through the user's groups, the node it denies.
DELETE FROM auth.user_permissions WHERE expires_at IS NOT NULL AND (expires_at <= now() OR value);
-- Expiring memberships are removed rather than kept for good. Groups usually
-- grant nodes, so losing a membership early is the safer side.
DELETE FROM auth.user_groups WHERE expires_at IS NOT NULL;
ALTER TABLE auth.user_permissions DROP COLUMN IF EXISTS expires_at;
ALTER TABLE auth.user_groups DROP COLUMN IF EXISTS expires_at;

-- +goose StatementEnd
