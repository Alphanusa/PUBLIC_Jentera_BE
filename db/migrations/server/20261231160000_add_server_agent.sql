-- +goose Up
-- True for a computer whose agent connects to Jentera, on Linux as well as on Windows.
-- What 20261231130000 says about "windows" servers holds for all of these.
ALTER TABLE server.servers ADD COLUMN agent BOOLEAN NOT NULL DEFAULT FALSE;
UPDATE server.servers SET agent = TRUE WHERE platform = 'windows';

-- +goose Down
DELETE FROM server.servers WHERE agent AND platform = 'linux';
ALTER TABLE server.servers DROP COLUMN agent;
