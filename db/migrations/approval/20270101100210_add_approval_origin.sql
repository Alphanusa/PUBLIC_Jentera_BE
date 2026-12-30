-- +goose Up
-- The AI whose session or command asks, as far as is known. A hint like session_id.
ALTER TABLE approval.requests
    ADD COLUMN connection_id UUID,
    ADD COLUMN connection_name TEXT,
    ADD COLUMN chat_id UUID,
    ADD COLUMN chat_name TEXT;
CREATE INDEX idx_requests_connection_id ON approval.requests (connection_id, created_at);

-- +goose Down
ALTER TABLE approval.requests DROP COLUMN chat_name, DROP COLUMN chat_id, DROP COLUMN connection_name, DROP COLUMN connection_id;
