-- +goose Up
CREATE SCHEMA IF NOT EXISTS wake;

-- What a chat has to look at: a task list, task, or agent of its own that is ready for it.
-- seen_by is the wait that told the chat. A newer notice about the same object replaces
-- one that nobody has seen.
CREATE TABLE wake.notices (
    id UUID PRIMARY KEY,
    connection_id UUID NOT NULL REFERENCES connection.connections (id) ON DELETE CASCADE,
    chat_id UUID NOT NULL REFERENCES connection.chats (id) ON DELETE CASCADE,
    about VARCHAR(20) NOT NULL,
    object_id UUID NOT NULL,
    list_id UUID,
    title TEXT NOT NULL,
    status VARCHAR(20) NOT NULL,
    seen_by TEXT,
    created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_notices_chat_id ON wake.notices (chat_id, created_at);
CREATE INDEX idx_notices_created_at ON wake.notices (created_at);

-- Where an app wants to hear of the notices of a chat (MCP Events). The id comes from the
-- connection, address, event, and chat. The secrets are encrypted with SECRET_KEY; the old
-- one signs too until old_secret_until.
CREATE TABLE wake.subscriptions (
    id TEXT PRIMARY KEY,
    connection_id UUID NOT NULL REFERENCES connection.connections (id) ON DELETE CASCADE,
    chat_id UUID NOT NULL REFERENCES connection.chats (id) ON DELETE CASCADE,
    url TEXT NOT NULL,
    secret BYTEA NOT NULL,
    old_secret BYTEA,
    old_secret_until TIMESTAMPTZ,
    expires_at TIMESTAMPTZ,
    last_error TEXT,
    delivered_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_subscriptions_chat_id ON wake.subscriptions (chat_id);
CREATE INDEX idx_subscriptions_connection_id ON wake.subscriptions (connection_id);

-- What still has to be sent. A row is gone once the app took it or it was tried enough.
CREATE TABLE wake.deliveries (
    id UUID PRIMARY KEY,
    notice_id UUID NOT NULL REFERENCES wake.notices (id) ON DELETE CASCADE,
    subscription_id TEXT NOT NULL REFERENCES wake.subscriptions (id) ON DELETE CASCADE,
    attempts INTEGER NOT NULL,
    next_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_deliveries_next_at ON wake.deliveries (next_at);
CREATE INDEX idx_deliveries_notice_id ON wake.deliveries (notice_id);
CREATE INDEX idx_deliveries_subscription_id ON wake.deliveries (subscription_id);

-- +goose Down
DROP SCHEMA wake CASCADE;
