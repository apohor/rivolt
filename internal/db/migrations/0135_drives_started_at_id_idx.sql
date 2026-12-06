-- migrate:no-transaction
-- The admin Live activity feed and fleet Errors page (internal/db/admin_fleet.go) read drives across all users,
-- newest first, inside a time window. The only started_at indexes on drives lead with user_id or vehicle_id, so without
-- this one each page is a full scan of drives plus a sort.
-- Built concurrently so drives stays writable while it builds.
-- Rollback: DROP INDEX CONCURRENTLY IF EXISTS drives_started_at_id_idx;
CREATE INDEX CONCURRENTLY IF NOT EXISTS drives_started_at_id_idx ON drives (started_at DESC, id DESC);
