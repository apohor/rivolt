-- migrate:no-transaction
-- The admin Live activity feed and fleet Errors page (internal/db/admin_fleet.go) read imports across all users,
-- newest first, inside a time window. The only started_at indexes on imports lead with user_id or vehicle_id, so without
-- this one each page is a full scan of imports plus a sort.
-- Built concurrently so imports stays writable while it builds.
-- Rollback: DROP INDEX CONCURRENTLY IF EXISTS imports_started_at_id_idx;
CREATE INDEX CONCURRENTLY IF NOT EXISTS imports_started_at_id_idx ON imports (started_at DESC, id DESC);
