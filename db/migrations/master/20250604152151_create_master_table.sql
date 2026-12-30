-- +goose Up
-- +goose StatementBegin

CREATE SCHEMA IF NOT EXISTS master;

CREATE TABLE master.masters (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    value VARCHAR(100) NOT NULL,
    category VARCHAR(100) NOT NULL,
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ
);

CREATE INDEX idx_masters_category ON master.masters(category);
CREATE INDEX idx_masters_deleted ON master.masters(deleted_at);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS master.masters;
DROP SCHEMA IF EXISTS master CASCADE;

-- +goose StatementEnd
