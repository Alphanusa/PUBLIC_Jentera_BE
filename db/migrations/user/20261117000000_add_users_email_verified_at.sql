-- +goose Up
-- +goose StatementBegin

-- When the user confirmed their email address; NULL until they open the link sent
-- to it, and login answers 403 "email_not_verified" meanwhile. Every user that
-- exists before this migration, the seeded admin included, counts as verified.
ALTER TABLE "user".users ADD COLUMN email_verified_at TIMESTAMPTZ;
UPDATE "user".users SET email_verified_at = created_at;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE "user".users DROP COLUMN IF EXISTS email_verified_at;

-- +goose StatementEnd
