-- +goose NO TRANSACTION

-- +goose Up
-- The hourly cleanup deletes the sessions past either expiry
-- (expires_at <= now OR absolute_expires_at <= now). expires_at has an index;
-- with this one, Postgres combines the two (BitmapOr) instead of reading the
-- whole table every hour. CONCURRENTLY builds it without blocking logins and
-- refreshes, which write auth.sessions; it cannot run inside a transaction. If
-- the build fails, it leaves an invalid index that IF NOT EXISTS would skip: drop
-- it before trying again.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_sessions_absolute_expires_at ON auth.sessions (absolute_expires_at);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS auth.idx_sessions_absolute_expires_at;
