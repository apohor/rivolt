-- migrate:no-transaction
-- The admin Vehicles header counts the vehicle rows a pod streams now (internal/db/admin_vehicles_page.go), the same
-- rows the Streaming filter lists: the live subscription leases, by Rivian vehicle id, joined to vehicles. The only
-- index on vehicles.rivian_vehicle_id leads with user_id, so without this the count reads every vehicle; with it, one
-- probe per live lease.
-- Built concurrently so vehicles stays writable while it builds.
-- Rollback: DROP INDEX CONCURRENTLY IF EXISTS vehicles_rivian_vehicle_id_idx;
CREATE INDEX CONCURRENTLY IF NOT EXISTS vehicles_rivian_vehicle_id_idx ON vehicles (rivian_vehicle_id);
