-- +goose Up
-- Names and links of the documents and repositories of the project. A user writes them, and
-- every agent of the project gets them.
ALTER TABLE connection.projects ADD COLUMN refs JSONB NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE connection.projects DROP COLUMN refs;
