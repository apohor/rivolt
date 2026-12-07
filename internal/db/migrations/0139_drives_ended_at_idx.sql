-- migrate:no-transaction
-- The admin pages' "driving now" (internal/db/admin_live.go) is the open live drive rows written in the last few
-- minutes: the recorder rewrites ended_at on the open row every few seconds during a drive. The only indexes on drives
-- lead with user_id or vehicle_id (or started_at), so without this one that set is a scan of every drive ever kept.
-- With it, the set is a range read of the rows written in the last minutes.
-- Built concurrently so drives stays writable while it builds.
-- Rollback: DROP INDEX CONCURRENTLY IF EXISTS drives_ended_at_idx;
CREATE INDEX CONCURRENTLY IF NOT EXISTS drives_ended_at_idx ON drives (ended_at);
