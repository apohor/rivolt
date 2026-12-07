-- 0138_deploy_config_reports.sql — which RIVOLT_* settings each server
-- process started with, for the admin site's read-only Deploy config page
-- (internal/deployconfig). One row per pod name, replaced when a pod of that
-- name starts again; rows older than deployconfig.Keep (7 days) are deleted
-- by the next write.
--
-- vars holds values only for settings on deployconfig.Shown (switches, sizes,
-- public addresses). Every other setting is listed by name as set, with no
-- value, so no secret is stored here. Read only by admins.
-- Rollback: DROP TABLE IF EXISTS deploy_config_reports;
CREATE TABLE IF NOT EXISTS deploy_config_reports (
    pod        TEXT        PRIMARY KEY,
    site       TEXT        NOT NULL DEFAULT '',
    role       TEXT        NOT NULL DEFAULT '',
    version    TEXT        NOT NULL DEFAULT '',
    admin_only BOOLEAN     NOT NULL DEFAULT FALSE,
    demo       BOOLEAN     NOT NULL DEFAULT FALSE,
    vars       JSONB       NOT NULL DEFAULT '[]',
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS deploy_config_reports_started_at ON deploy_config_reports (started_at);
