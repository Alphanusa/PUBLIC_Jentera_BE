-- Names and links of the documents and repositories of a project.
--
-- +goose Up
ALTER TABLE connection_projects ADD COLUMN refs TEXT NOT NULL DEFAULT '[]';
