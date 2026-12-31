-- +goose Up
-- What the AI was doing when it asked, so that the answer is logged there too.
ALTER TABLE approval.requests
    ADD COLUMN activity_id UUID,
    ADD COLUMN step_id UUID;

-- +goose Down
ALTER TABLE approval.requests DROP COLUMN step_id, DROP COLUMN activity_id;
