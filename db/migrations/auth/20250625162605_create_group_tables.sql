-- +goose Up
-- +goose StatementBegin
CREATE SCHEMA IF NOT EXISTS auth;

-- A group holds permission nodes and inherits the nodes of its parent groups. The
-- built-in groups "admin" and "default" are created below; the API refuses to
-- delete or rename them.
CREATE TABLE auth.groups (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name VARCHAR(100) NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL
);

-- node is a permission node ("user.user.read") or a wildcard at the end ("user.*",
-- "*"). value false denies it.
CREATE TABLE auth.group_permissions (
    group_id UUID NOT NULL REFERENCES auth.groups (id) ON DELETE CASCADE,
    node VARCHAR(255) NOT NULL,
    value BOOLEAN NOT NULL,
    PRIMARY KEY (group_id, node)
);

CREATE TABLE auth.group_parents (
    group_id UUID NOT NULL REFERENCES auth.groups (id) ON DELETE CASCADE,
    parent_id UUID NOT NULL REFERENCES auth.groups (id) ON DELETE CASCADE,
    PRIMARY KEY (group_id, parent_id),
    CHECK (group_id <> parent_id)
);

CREATE INDEX idx_group_parents_parent_id ON auth.group_parents (parent_id);

-- A single row. version goes up in the same transaction as every change to groups,
-- nodes, or memberships. Access tokens carry the version they were built from, so
-- the API can tell which tokens hold outdated permissions.
CREATE TABLE auth.permission_state (
    id BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (id),
    version BIGINT NOT NULL
);

INSERT INTO auth.permission_state (version) VALUES (1);

INSERT INTO auth.groups (name, description) VALUES
    ('admin', 'Full access'),
    ('default', 'Given to every new user: read basic data');

INSERT INTO auth.group_permissions (group_id, node, value)
SELECT id, '*', TRUE FROM auth.groups WHERE name = 'admin';

INSERT INTO auth.group_permissions (group_id, node, value)
SELECT g.id, n.node, TRUE
FROM auth.groups g,
     unnest(ARRAY['user.user.list', 'master.master.read', 'template.template.read']) AS n (node)
WHERE g.name = 'default';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS auth.permission_state;
DROP TABLE IF EXISTS auth.group_parents;
DROP TABLE IF EXISTS auth.group_permissions;
DROP TABLE IF EXISTS auth.groups;
DROP SCHEMA IF EXISTS auth CASCADE;
-- +goose StatementEnd
