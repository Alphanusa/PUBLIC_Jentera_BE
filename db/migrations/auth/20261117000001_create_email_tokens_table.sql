-- +goose Up
-- +goose StatementBegin

-- Tokens of the links sent by email: purpose "verify" confirms the address,
-- "reset" sets a new password. Like refresh tokens, the token itself is never
-- stored; token_hash holds its SHA-256 (hex). email is the address the link went
-- to, so the token stops working when the user's email changes. A token works
-- once (used_at) and until expires_at; a new token deletes the user's older ones
-- of the same purpose.
CREATE TABLE auth.email_tokens (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES "user".users (id) ON DELETE CASCADE,
    purpose VARCHAR(10) NOT NULL CHECK (purpose IN ('verify', 'reset')),
    email VARCHAR(100) NOT NULL,
    token_hash CHAR(64) NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    used_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL
);

CREATE UNIQUE INDEX idx_email_tokens_token_hash ON auth.email_tokens (token_hash);
CREATE INDEX idx_email_tokens_user_id ON auth.email_tokens (user_id, purpose);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS auth.email_tokens;

-- +goose StatementEnd
