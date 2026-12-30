-- +goose Up
-- +goose StatementBegin

CREATE SCHEMA IF NOT EXISTS "user";

CREATE TABLE "user".users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email VARCHAR(100) NOT NULL,
    password VARCHAR(255) NOT NULL,
    name VARCHAR(100) NOT NULL,
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ
);

CREATE INDEX idx_users_deleted_at ON "user".users (deleted_at);

-- Email is unique among active users only, ignoring letter case: a soft-deleted user's
-- email can be registered again, and Budi@x.com and budi@x.com are the same account.
CREATE UNIQUE INDEX users_email_active_key ON "user".users (lower(email)) WHERE deleted_at IS NULL;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS "user".users;
DROP SCHEMA IF EXISTS "user" CASCADE;

-- +goose StatementEnd
