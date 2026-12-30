-- +goose Up
-- +goose StatementBegin

-- A third purpose of email tokens, "change_email": the link that confirms a new
-- address the user asked for (POST /v1/auth/change-email). Its email column holds
-- the new address, not the user's current one. The name needs a longer column.
ALTER TABLE auth.email_tokens DROP CONSTRAINT email_tokens_purpose_check;
ALTER TABLE auth.email_tokens ALTER COLUMN purpose TYPE VARCHAR(20);
ALTER TABLE auth.email_tokens ADD CONSTRAINT email_tokens_purpose_check
    CHECK (purpose IN ('verify', 'reset', 'change_email'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- Pending email changes are dropped, so their links stop working; the users ask
-- again. Verification and reset links are kept.
DELETE FROM auth.email_tokens WHERE purpose = 'change_email';
ALTER TABLE auth.email_tokens DROP CONSTRAINT email_tokens_purpose_check;
ALTER TABLE auth.email_tokens ALTER COLUMN purpose TYPE VARCHAR(10);
ALTER TABLE auth.email_tokens ADD CONSTRAINT email_tokens_purpose_check
    CHECK (purpose IN ('verify', 'reset'));

-- +goose StatementEnd
