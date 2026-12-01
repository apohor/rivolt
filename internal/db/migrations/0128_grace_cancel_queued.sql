-- 0128_grace_cancel_queued.sql
--
-- A paid Stripe subscription whose renewal failed stays Pro for a 7-day grace after its period end; when the grace runs out Pro ends, and
-- the subscription is cancelled at Stripe so Stripe's own retries can no longer charge a person who has no Pro. grace_cancel_queued_at is
-- the one-time mark of that queued cancel: it is set in the same transaction that queues it, so a repeated sweep (or another replica)
-- never queues it twice. A webhook that puts the row back to active clears it, so a later failure can queue again.
-- Additive: a nullable column, no default, nothing reads it until the sweep ships.
SET LOCAL lock_timeout = '2s';
ALTER TABLE entitlements ADD COLUMN IF NOT EXISTS grace_cancel_queued_at TIMESTAMPTZ;
