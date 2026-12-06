-- migrate:no-transaction
-- The admin Users list pages newest first by (created_at, id) (internal/db/admin_users_page.go). Without an index on
-- those columns every page is a full scan of users plus a sort; with it a page reads only its rows, also for the
-- "admins" and "disabled" filters, which walk the index and test each row. The only other created_at index,
-- users_setup_nudge_idx, is partial and doesn't serve the list.
-- Built concurrently so users stays writable while it builds.
-- Rollback: DROP INDEX CONCURRENTLY IF EXISTS users_created_at_id_idx;
CREATE INDEX CONCURRENTLY IF NOT EXISTS users_created_at_id_idx ON users (created_at DESC, id DESC);
