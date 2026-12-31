-- What a chat has to look at. The Local workspace has no address, so no app subscribes and
-- the last two tables stay empty; they are here because the code is the same.
--
-- +goose Up
CREATE TABLE wake_notices (
    id TEXT PRIMARY KEY,
    connection_id TEXT NOT NULL REFERENCES connection_connections (id) ON DELETE CASCADE,
    chat_id TEXT NOT NULL REFERENCES connection_chats (id) ON DELETE CASCADE,
    about TEXT NOT NULL,
    object_id TEXT NOT NULL,
    list_id TEXT,
    title TEXT NOT NULL,
    status TEXT NOT NULL,
    seen_by TEXT,
    created_at TIMESTAMP NOT NULL
);
CREATE INDEX idx_notices_chat_id ON wake_notices (chat_id, created_at);
CREATE INDEX idx_notices_created_at ON wake_notices (created_at);

CREATE TABLE wake_subscriptions (
    id TEXT PRIMARY KEY,
    connection_id TEXT NOT NULL REFERENCES connection_connections (id) ON DELETE CASCADE,
    chat_id TEXT NOT NULL REFERENCES connection_chats (id) ON DELETE CASCADE,
    url TEXT NOT NULL,
    secret BLOB NOT NULL,
    old_secret BLOB,
    old_secret_until TIMESTAMP,
    expires_at TIMESTAMP,
    last_error TEXT,
    delivered_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL
);
CREATE INDEX idx_subscriptions_chat_id ON wake_subscriptions (chat_id);
CREATE INDEX idx_subscriptions_connection_id ON wake_subscriptions (connection_id);

CREATE TABLE wake_deliveries (
    id TEXT PRIMARY KEY,
    notice_id TEXT NOT NULL REFERENCES wake_notices (id) ON DELETE CASCADE,
    subscription_id TEXT NOT NULL REFERENCES wake_subscriptions (id) ON DELETE CASCADE,
    attempts INTEGER NOT NULL,
    next_at TIMESTAMP NOT NULL
);
CREATE INDEX idx_deliveries_next_at ON wake_deliveries (next_at);
CREATE INDEX idx_deliveries_notice_id ON wake_deliveries (notice_id);
CREATE INDEX idx_deliveries_subscription_id ON wake_deliveries (subscription_id);
