-- +goose Up
-- +goose StatementBegin

-- The session that asked for a change_email link. Ending that session (logout,
-- logout of every device, revoking the device, a password reset, or a password
-- change that logs out) deletes the link with it, so whoever asked for it from a
-- stolen session loses it once the user recovers the account. Verification and
-- reset links have none. change_email links stored before this column have none
-- either, and the API refuses them (the users ask for a new link).
ALTER TABLE auth.email_tokens
    ADD COLUMN session_id UUID REFERENCES auth.sessions (id) ON DELETE CASCADE;

-- Deleting a session looks its links up by this column.
CREATE INDEX idx_email_tokens_session_id ON auth.email_tokens (session_id) WHERE session_id IS NOT NULL;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- Links keep working without their session, as before the column.
ALTER TABLE auth.email_tokens DROP COLUMN session_id;

-- +goose StatementEnd
