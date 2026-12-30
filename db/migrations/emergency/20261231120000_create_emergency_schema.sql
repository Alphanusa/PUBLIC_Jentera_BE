-- +goose Up
CREATE SCHEMA IF NOT EXISTS emergency;

-- One row: whether all AI is stopped, and who last stopped or resumed it.
CREATE TABLE emergency.state (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    stopped BOOLEAN NOT NULL,
    by_id UUID,
    by_name TEXT,
    at TIMESTAMPTZ,
    note VARCHAR(500) NOT NULL
);
INSERT INTO emergency.state (id, stopped, note) VALUES (1, FALSE, '');

-- +goose Down
DROP SCHEMA emergency CASCADE;
