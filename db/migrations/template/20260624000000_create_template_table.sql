-- +goose Up
-- +goose StatementBegin

CREATE SCHEMA IF NOT EXISTS template;

CREATE TABLE template.templates (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    value VARCHAR(100),
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ
);

CREATE INDEX idx_templates_deleted_at ON template.templates (deleted_at);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS template.templates;
DROP SCHEMA IF EXISTS template CASCADE;

-- +goose StatementEnd
