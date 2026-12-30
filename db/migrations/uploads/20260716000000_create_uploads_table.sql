-- +goose Up
-- +goose StatementBegin

CREATE SCHEMA IF NOT EXISTS uploads;

CREATE TABLE uploads.files (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL,
    bucket VARCHAR(255) NOT NULL,
    object_key TEXT NOT NULL UNIQUE,
    filename TEXT NOT NULL,
    content_type VARCHAR(255),
    -- Purpose (document, image, video, ...) whose rules in the uploads service limit
    -- the size and content type.
    purpose VARCHAR(50) NOT NULL DEFAULT 'document',
    size BIGINT NOT NULL DEFAULT 0,
    status VARCHAR(20) NOT NULL DEFAULT 'pending',
    s3_upload_id TEXT,
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ
);

CREATE INDEX idx_uploads_files_user_id ON uploads.files (user_id);
CREATE INDEX idx_uploads_files_deleted_at ON uploads.files (deleted_at);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS uploads.files;
DROP SCHEMA IF EXISTS uploads CASCADE;

-- +goose StatementEnd
