-- 0131_vehicle_state_operator_guard.sql: the repair role may write vehicle_state, under the operator guard (0108).
--
-- Why: when two accounts hold one Rivian vehicle, only one of them recorded it until rivolt #2728 (Dec 5 2026). Backfilling the other
-- account's gap needs its vehicle_state rows (the charts, sleep, efficiency and drive detail read them), copied from the account that
-- recorded. The repair role's grants come from db.GrantRepair at boot (repairWriteTables, which this release extends to vehicle_state);
-- this file adds the guard trigger those writes need, the same as 0108's five tables.
--
-- vehicle_state is partitioned by month: a row trigger on the parent is cloned onto every partition, today's and the ones made later
-- (rivolt_ensure_vehicle_state_partition). The WHEN clause keeps it off every role but the repair role, so the recorder's writes never run it.
-- Additive: one trigger; nothing is dropped. A failed run rolls back whole, so it needs no IF NOT EXISTS. CREATE TRIGGER takes SHARE ROW EXCLUSIVE on the parent and each partition and waits behind a write; the bounded
-- lock_timeout (SET LOCAL: each migration runs in its own transaction) fails an attempt on a busy table instead of queueing the recorder
-- behind it. The runner retries within its budget; if every attempt fails the migration Job fails, the new pods wait for the schema and
-- the old ones keep serving.
SET LOCAL lock_timeout = '2s';

CREATE TRIGGER rivolt_operator_guard BEFORE INSERT OR UPDATE OR DELETE ON vehicle_state
    FOR EACH ROW WHEN (current_user = 'rivolt_repair') EXECUTE FUNCTION rivolt_operator_guard();
