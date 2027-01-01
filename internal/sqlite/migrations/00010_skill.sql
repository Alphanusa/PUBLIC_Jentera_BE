-- Guides of the person for AI, and those that an AI chose for a task.
--
-- +goose Up
CREATE TABLE skill_skills (
    id TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL,
    name TEXT NOT NULL,
    about TEXT NOT NULL,
    needs TEXT NOT NULL,
    worker TEXT NOT NULL,
    leader BOOLEAN NOT NULL,
    enabled BOOLEAN NOT NULL,
    active BOOLEAN NOT NULL,
    scripts BOOLEAN NOT NULL,
    content TEXT NOT NULL,
    proposal TEXT,
    proposed TEXT,
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL,
    UNIQUE (owner_id, name)
);

ALTER TABLE task_tasks ADD COLUMN skills TEXT NOT NULL DEFAULT '[]';
