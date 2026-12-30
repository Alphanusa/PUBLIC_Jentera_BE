-- +goose Up
-- The one row holds this Jentera's id. Servers may be shared with other Jenteras, which
-- tell each other apart by it, so it never changes.
CREATE TABLE server.installation (
    id UUID PRIMARY KEY,
    single BOOLEAN NOT NULL DEFAULT TRUE UNIQUE CHECK (single)
);
INSERT INTO server.installation (id) VALUES (gen_random_uuid());

-- +goose Down
DROP TABLE server.installation;
