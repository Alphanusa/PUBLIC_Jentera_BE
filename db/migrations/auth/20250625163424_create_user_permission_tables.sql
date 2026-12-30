-- +goose Up
-- +goose StatementBegin
CREATE TABLE auth.user_groups (
    user_id UUID NOT NULL REFERENCES "user".users (id) ON DELETE CASCADE,
    group_id UUID NOT NULL REFERENCES auth.groups (id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, group_id)
);

CREATE INDEX idx_user_groups_group_id ON auth.user_groups (group_id);

-- Nodes given to (or, with value false, denied to) one user directly. They beat
-- the user's groups for the same node.
CREATE TABLE auth.user_permissions (
    user_id UUID NOT NULL REFERENCES "user".users (id) ON DELETE CASCADE,
    node VARCHAR(255) NOT NULL,
    value BOOLEAN NOT NULL,
    PRIMARY KEY (user_id, node)
);

INSERT INTO auth.user_groups (user_id, group_id)
SELECT u.id, g.id
FROM "user".users u, auth.groups g
WHERE u.email = 'admin@example.com' AND g.name = 'admin';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS auth.user_permissions;
DROP TABLE IF EXISTS auth.user_groups;
-- +goose StatementEnd
