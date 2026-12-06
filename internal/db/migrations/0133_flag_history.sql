-- 0133_flag_history.sql — the full value of an operator flag before and after
-- each change made through the admin settings page, so a change can be
-- reverted from its audit row.
--
-- admin_audit keeps only a summary of a flag's value (switches and counts,
-- never user or vehicle ids), which is not enough to put the old value back.
-- One row per change, written in the same transaction as the flags update by
-- flags.Store.SetIfUnchanged, keyed by the admin_audit row of that request.
-- `before` is NULL when no row was stored (the flag read as its default).
-- Values hold the same ids the flags table already holds, and are read only
-- by admins. Kept as long as admin_audit (adminaudit.Retention, purged with
-- it). No foreign key on purpose: like admin_audit, it must outlive what it
-- names.
-- Rollback: DROP TABLE IF EXISTS flag_history;
CREATE TABLE IF NOT EXISTS flag_history (
    audit_id BIGINT      PRIMARY KEY,
    name     TEXT        NOT NULL,
    before   JSONB,
    after    JSONB       NOT NULL,
    actor    TEXT        NOT NULL DEFAULT '',
    at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS flag_history_at ON flag_history (at);
