-- migrate:no-transaction
-- The admin fleet Errors page (internal/db/admin_fleet.go) counts and lists accounts whose Rivian receipts sync last
-- failed. rivian_receipt_sync holds one row per account, so without this partial index that read scans every row;
-- with it the read is proportional to the failing set.
-- Built concurrently so rivian_receipt_sync stays writable while it builds.
-- Rollback: DROP INDEX CONCURRENTLY IF EXISTS rivian_receipt_sync_error_idx;
CREATE INDEX CONCURRENTLY IF NOT EXISTS rivian_receipt_sync_error_idx ON rivian_receipt_sync (last_attempt_at DESC) WHERE last_error IS NOT NULL;
