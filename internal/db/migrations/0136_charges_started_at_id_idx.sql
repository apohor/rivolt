-- migrate:no-transaction
-- The admin Live activity feed and fleet Errors page (internal/db/admin_fleet.go) read charges across all users,
-- newest first, inside a time window. The only started_at indexes on charges lead with user_id or vehicle_id, so without
-- this one each page is a full scan of charges plus a sort.
-- Built concurrently so charges stays writable while it builds.
-- Rollback: DROP INDEX CONCURRENTLY IF EXISTS charges_started_at_id_idx;
CREATE INDEX CONCURRENTLY IF NOT EXISTS charges_started_at_id_idx ON charges (started_at DESC, id DESC);
