-- A vehicle whose Rivian access is refused (both live subscriptions end FORBIDDEN, no frame since) is probed slowly and records nothing. The pod
-- that holds its lease stamps this column on each publish tick while the refusal stands and clears it when it ends, so the Grafana rule "Rivolt
-- vehicle leased but not streaming" (read-only on this table) can skip a truck that is silent for that reason. A stamp older than a few minutes
-- means the holder is gone and counts for nothing. Nothing else reads it; vehicles and their data are untouched.
-- Rollback: remove the column again (nothing reads it but the alert rule, which tolerates its absence only after that rule is reverted first).
SET LOCAL lock_timeout = '2s';
ALTER TABLE subscription_leases ADD COLUMN IF NOT EXISTS access_refused_seen_at timestamptz;
