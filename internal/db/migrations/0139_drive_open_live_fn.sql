-- 0139_drive_open_live_fn.sql
--
-- rivolt_drive_open_live(source, metadata): whether a drive row is a live drive the recorder still holds open
-- (metadata.open, set while the drive runs and taken off when it closes or the janitor clears an orphan). It exists so
-- the partial index of 0140 can name the open rows: a no-transaction migration may hold no quote, so its predicate
-- calls this function instead of spelling out the two string comparisons. Queries use the same call
-- (internal/db/admin_live.go).
--
-- IMMUTABLE: it reads only its arguments, so an index predicate may use it.
-- Rollback (after 0140's index is dropped): DROP FUNCTION rivolt_drive_open_live(text, jsonb);
SET LOCAL lock_timeout = '2s';

CREATE OR REPLACE FUNCTION rivolt_drive_open_live(source TEXT, metadata JSONB) RETURNS BOOLEAN
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
AS $$ SELECT source = 'live' AND (metadata->>'open') = 'true' $$;
