-- +goose Up
-- +goose StatementBegin

-- The admin group membership is added by the auth migration that creates
-- auth.user_groups.
INSERT INTO "user".users (email, password, name)
VALUES (
    'admin@example.com',
    '$2a$12$E7ciu1jpH/Ptg94T/Rtdk.UAl9y5gBbdl6J6GmURzzNMV.PAXKGyO',
    'Admin'
);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DELETE FROM "user".users
WHERE email = 'admin@example.com';

-- +goose StatementEnd
