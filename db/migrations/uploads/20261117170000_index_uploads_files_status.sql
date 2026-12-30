-- +goose NO TRANSACTION

-- +goose Up
-- The hourly cleanup looks for the uploads still pending after 24 hours, oldest
-- first (status = 'pending' AND created_at < cutoff ORDER BY created_at). Without
-- an index Postgres reads the whole table every hour on every replica; with this
-- one it reads only those uploads, already in order. CONCURRENTLY builds it without
-- blocking uploads, which write uploads.files; it cannot run inside a transaction,
-- so goose runs each statement on its own. A failed concurrent build leaves an
-- invalid index behind, which CREATE INDEX IF NOT EXISTS would keep while goose
-- records the migration as applied: drop any leftover first, then build it again.
DROP INDEX CONCURRENTLY IF EXISTS uploads.idx_uploads_files_status_created_at;
CREATE INDEX CONCURRENTLY idx_uploads_files_status_created_at ON uploads.files (status, created_at);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS uploads.idx_uploads_files_status_created_at;
