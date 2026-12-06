-- migrate:no-transaction
-- The admin Vehicles list pages every vehicle newest first by (created_at, id) (internal/db/admin_vehicles_page.go).
-- Without an index on those columns each page is a full scan of vehicles plus a sort; with it a page reads only its
-- rows. The existing vehicles indexes lead with user_id and don't serve a fleet-wide list.
-- Built concurrently so vehicles stays writable while it builds.
-- Rollback: DROP INDEX CONCURRENTLY IF EXISTS vehicles_created_at_id_idx;
CREATE INDEX CONCURRENTLY IF NOT EXISTS vehicles_created_at_id_idx ON vehicles (created_at DESC, id DESC);
