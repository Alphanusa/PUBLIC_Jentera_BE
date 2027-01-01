-- Which version of the guide of its role a chat got.
--
-- +goose Up
ALTER TABLE connection_chats ADD COLUMN role_version TEXT NOT NULL DEFAULT '';
