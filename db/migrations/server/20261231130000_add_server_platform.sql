-- +goose Up
-- A "windows" server is a PC whose agent connects to Jentera. It has no host or port,
-- and its host_key is the key that the PC registered with. Windows account names carry
-- the name of the PC, so they are longer.
ALTER TABLE server.servers ADD COLUMN platform VARCHAR(10) NOT NULL DEFAULT 'linux';
ALTER TABLE server.servers ALTER COLUMN username TYPE VARCHAR(256);

-- +goose Down
DELETE FROM server.servers WHERE platform <> 'linux';
ALTER TABLE server.servers ALTER COLUMN username TYPE VARCHAR(32);
ALTER TABLE server.servers DROP COLUMN platform;
