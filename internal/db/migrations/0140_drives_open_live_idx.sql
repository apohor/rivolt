-- migrate:no-transaction
-- The admin pages' "driving now" (internal/db/admin_live.go) is the live drives the recorder still holds open,
-- written in the last few minutes. Only a handful of drives are open at any time, but the only indexes on drives lead
-- with user_id or vehicle_id (or started_at) over every drive ever kept: this partial index holds just the open rows
-- (rivolt_drive_open_live, 0139), by when they were last written.
-- Built concurrently so drives stays writable while it builds.
-- Rollback: DROP INDEX CONCURRENTLY IF EXISTS drives_open_live_idx;
CREATE INDEX CONCURRENTLY IF NOT EXISTS drives_open_live_idx ON drives (ended_at) WHERE rivolt_drive_open_live(source, metadata);
