-- +goose Up
CREATE SCHEMA IF NOT EXISTS skill;

-- Guides of a person for AI, with their scripts and other files. worker tells when an agent
-- that an AI leads gets one: "chosen" by the AI for its task, "always", or "never". leader is
-- for the leading chat. content is {"text", "files"}. proposal and proposed are what such a
-- chat wants the skill to be, until the person agrees. A new one is not active before that.
CREATE TABLE skill.skills (
    id UUID PRIMARY KEY,
    owner_id UUID NOT NULL,
    name VARCHAR(64) NOT NULL,
    about TEXT NOT NULL,
    needs TEXT NOT NULL,
    worker VARCHAR(20) NOT NULL,
    leader BOOLEAN NOT NULL,
    enabled BOOLEAN NOT NULL,
    active BOOLEAN NOT NULL,
    scripts BOOLEAN NOT NULL,
    content JSONB NOT NULL,
    proposal JSONB,
    proposed JSONB,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    UNIQUE (owner_id, name)
);

-- +goose Down
DROP SCHEMA skill CASCADE;
