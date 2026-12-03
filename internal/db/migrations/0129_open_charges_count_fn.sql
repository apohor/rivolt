-- 0129_open_charges_count_fn.sql
--
-- One number for the CNPG exporter (:9187): how many charges are open right now (state charging_active, last sample under 10 minutes old),
-- read by the switchover preflight. The exporter runs as cnpg_metrics_exporter, a role with pg_monitor and nothing on the tables; charges has
-- row-level security keyed on app.user_id. So the role gets no grant on charges: it may only EXECUTE this function and nothing else.
--
-- SECURITY DEFINER: the function runs as its owner (the migration role, which owns charges). charges has RLS enabled but NOT forced
-- (0008), so its owner is exempt and the count covers every user. search_path is pinned (pg_catalog, pg_temp) and every name is schema-qualified. It raises if RLS is forced on charges (the count would be a silent 0). It returns
-- one bigint and takes no argument, so it exposes no row, id, user or position.
--
-- The WHERE is the same as `rivolt open-charges snapshot` and the switchover window's OPEN_CHARGES_SQL (open_charges_count_test.go checks
-- the app's copy). The role may not exist yet (a fresh database, CI, a restore): its grant is then skipped with a notice.
SET LOCAL lock_timeout = '2s';

CREATE SCHEMA IF NOT EXISTS metrics;
REVOKE ALL ON SCHEMA metrics FROM PUBLIC;

-- plpgsql, not sql: it must refuse when RLS is forced on charges. With FORCE the owner is no longer exempt, the count would silently be 0
-- ("no open charges") and the preflight would fail open; an error makes the exporter report it instead.
CREATE OR REPLACE FUNCTION metrics.open_charges_count() RETURNS bigint
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
AS $$
DECLARE
    n bigint;
BEGIN
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_class WHERE oid = 'public.charges'::regclass AND relforcerowsecurity) THEN
        RAISE EXCEPTION 'row-level security is forced on charges: this count would read 0 for every user';
    END IF;
    SELECT count(*) INTO n FROM public.charges
     WHERE final_state LIKE 'charging\_active%' AND ended_at > now() - interval '10 minutes';
    RETURN n;
END
$$;

REVOKE ALL ON FUNCTION metrics.open_charges_count() FROM PUBLIC;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'cnpg_metrics_exporter') THEN
        RAISE NOTICE 'role cnpg_metrics_exporter does not exist; skipping the open-charges count grant';
        RETURN;
    END IF;
    GRANT USAGE ON SCHEMA metrics TO cnpg_metrics_exporter;
    GRANT EXECUTE ON FUNCTION metrics.open_charges_count() TO cnpg_metrics_exporter;
END
$$;
