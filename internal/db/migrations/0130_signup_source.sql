-- 0130_signup_source.sql
--
-- Where an account came from, set once when it is created (internal/signupsource):
--   signup_client: ios_app (the iPhone app's sign-in sheet), web_mobile, web_desktop, or unknown;
--   signup_source: a small bucket from the landing page's utm_source or referrer host (app_store, google, reddit, ...), or unknown.
-- Closed vocabularies only (internal/signupsource normalizes anything else to 'unknown' before the insert), never a URL, referrer or IP.
-- No CHECK constraint: a new CHECK is a contract change that release.yml refuses to ship without break-glass (docs/sdlc), and the only
-- writers are the two insert paths in internal/db, which take signupsource.Info.Normalize()d values.
-- Accounts made before this file, by an admin, or under Do Not Track / Global Privacy Control stay 'unknown'. Readable by the reporting role (grafana_ro) with the rest of users.
--
-- user_session_activity: the sessions table without its token hash, IP or User-Agent (the reporting role can't read sessions), for the
-- engagement dashboard's active-user and retention panels. A view runs with its owner's privileges, like user_rivian_connected (0052).
-- sessions has row-level security enabled but not forced (0008), so the owner reads every row through the view; forcing it on sessions
-- would make this view return no rows (grafana_ro sets no app.user_id). Granted through readonlyTables (internal/db/readonly.go).
--
-- Rollback: DROP VIEW user_session_activity; ALTER TABLE users DROP COLUMN signup_client, DROP COLUMN signup_source.
SET LOCAL lock_timeout = '2s';

ALTER TABLE users
    ADD COLUMN IF NOT EXISTS signup_client text NOT NULL DEFAULT 'unknown',
    ADD COLUMN IF NOT EXISTS signup_source text NOT NULL DEFAULT 'unknown';

CREATE OR REPLACE VIEW user_session_activity AS
SELECT s.user_id, s.kind, s.created_at, s.last_seen_at
FROM sessions s;
