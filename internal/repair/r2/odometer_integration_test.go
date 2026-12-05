//go:build integration

package r2_test

import (
	"context"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/repair/operator"
	"github.com/apohor/rivolt/internal/repair/r2"
	"github.com/apohor/rivolt/internal/rivian"
	"github.com/apohor/rivolt/internal/testpg"
)

// The odometer mode end to end on synthetic rows: the plan keeps the
// stored drive and drops the trip that overlaps it; the apply inserts
// only the new trips (tagged r2-odometer) and touches nothing else; a
// second apply of the same plan refuses; the restore removes exactly the
// inserted drives.
func TestOdometerApplyRestore(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pool, err := db.Open(ctx, testpg.DSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	uid, err := db.EnsureUser(ctx, pool, "r2odo")
	if err != nil {
		t.Fatal(err)
	}
	const rid = "01-000000077"
	if _, err := pool.ExecContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model, pack_kwh) VALUES ($1,$2,'R2',90)`, uid, rid); err != nil {
		t.Fatal(err)
	}
	v, err := r2.LoadVehicle(ctx, pool, rid)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	sec := func(s int) time.Time { return base.Add(time.Duration(s) * time.Second) }
	// The stored drive the recorder did catch: 2 h in, 20 min long.
	if _, err := pool.ExecContext(ctx, `INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, distance_mi, source)
		VALUES ($1,$2,'live_stored',$3,$4,5,'live')`, uid, v.ID, sec(7200), sec(8400)); err != nil {
		t.Fatal(err)
	}
	// Power blank throughout. Trip A at 10–15 min; trip B overlaps the
	// stored drive; trip C at 4 h.
	odo := 30000.0
	var rows []r2.Row
	add := func(s int, dkm float64) {
		odo += dkm * 0.621371
		rows = append(rows, r2.Row{At: sec(s), OdoMi: odo, SoC: 60, Lat: 30, Lon: -100 + odo/1000})
	}
	for s := 0; s <= 600; s += 300 {
		add(s, 0)
	}
	for s := 660; s <= 900; s += 60 {
		add(s, 1)
	}
	for s := 1200; s <= 7200; s += 300 {
		add(s, 0)
	}
	for s := 7260; s <= 7500; s += 60 {
		add(s, 1)
	}
	for s := 7800; s <= 14400; s += 300 {
		add(s, 0)
	}
	for s := 14460; s <= 14700; s += 60 {
		add(s, 2)
	}
	add(15000, 0)
	add(15300, 0)

	since, until := sec(0), sec(16000)
	drives, err := r2.LoadDrives(ctx, pool, v, since, until)
	if err != nil {
		t.Fatal(err)
	}
	trips, sil := r2.OdometerTrips(rows)
	if len(trips) != 3 || len(sil) != 0 {
		t.Fatalf("%d trips, %d silences", len(trips), len(sil))
	}
	plan, err := r2.MakeInsertPlan(v, since, until, trips, nil, drives, nil)
	if err != nil {
		t.Fatal(err)
	}
	plan.RepairTag = "r2-odometer"
	if len(plan.InsertDrives) != 2 || len(plan.KeptDrives) != 1 || len(plan.Skipped) != 1 {
		t.Fatalf("plan: %d insert, %d kept, skipped %q", len(plan.InsertDrives), len(plan.KeptDrives), plan.Skipped)
	}

	var backup []r2.BackupRow
	sink := func(rs []r2.BackupRow) error { backup = append(backup, rs...); return nil }
	if err := r2.Apply(ctx, pool, plan, rivian.EncodePolyline, sink); err != nil {
		t.Fatal(err)
	}
	var n, tagged, stored int
	if err := pool.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE metadata->>'repair' = 'r2-odometer'),
		count(*) FILTER (WHERE external_id = 'live_stored' AND distance_mi = 5)
		FROM drives WHERE vehicle_id = $1`, v.ID).Scan(&n, &tagged, &stored); err != nil {
		t.Fatal(err)
	}
	if n != 3 || tagged != 2 || stored != 1 {
		t.Fatalf("after apply: %d drives, %d tagged, stored intact %d", n, tagged, stored)
	}
	for _, b := range backup {
		if b.Kind != "inserted_drive" {
			t.Errorf("an insert-only apply backed up a %s row", b.Kind)
		}
	}

	// The same plan again: the trips now overlap stored drives.
	err = r2.Apply(ctx, pool, plan, rivian.EncodePolyline, func([]r2.BackupRow) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "overlaps") {
		t.Fatalf("second apply: %v", err)
	}
	// An insert-only plan that lists a delete is refused.
	bad := plan
	bad.DeleteDrives = drives
	if err := r2.Apply(ctx, pool, bad, rivian.EncodePolyline, func([]r2.BackupRow) error { return nil }); err == nil {
		t.Fatal("insert-only plan with deletes applied")
	}

	if err := r2.Restore(ctx, pool, v, backup); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE external_id = 'live_stored') FROM drives WHERE vehicle_id = $1`, v.ID).Scan(&n, &stored); err != nil {
		t.Fatal(err)
	}
	if n != 1 || stored != 1 {
		t.Fatalf("after restore: %d drives (stored %d), want only the stored drive", n, stored)
	}
}

// The insert-only apply and its restore run on the audited path: the
// repair role with an open operator action, as RIVOLT_REPAIR_DATABASE_URL
// runs them. The role has no DELETE on the drive dependents, so the
// apply must not touch them.
func TestOdometerApplyRestoreAsRepairRole(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	dsn := testpg.DSN(ctx, t)
	owner, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	var have bool
	if err := owner.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'rivolt_repair')`).Scan(&have); err != nil {
		t.Fatal(err)
	}
	q := `CREATE ROLE rivolt_repair LOGIN BYPASSRLS PASSWORD 'test-pw'`
	if have {
		q = `ALTER ROLE rivolt_repair PASSWORD 'test-pw'`
	}
	if _, err := owner.ExecContext(ctx, q); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.GrantRepair(ctx, owner); err != nil || !ok {
		t.Fatalf("grant ok=%v err=%v", ok, err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("rivolt_repair", "test-pw")
	uid, err := db.EnsureUser(ctx, owner, "r2odo-role")
	if err != nil {
		t.Fatal(err)
	}
	const rid = "01-000000078"
	if _, err := owner.ExecContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model, pack_kwh) VALUES ($1,$2,'R2',90)`, uid, rid); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{operator.EnvDSN: u.String(), operator.EnvRole: "lead", operator.EnvReason: "r2 odometer test"}
	open := func() *operator.Run {
		t.Helper()
		run, err := operator.Open(ctx, "repair-r2-history", true, strings.Repeat("ab", 32), func(k string) string { return env[k] }, "", io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	run := open()
	v, err := r2.LoadVehicle(ctx, run.Pool, rid)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	trip := r2.Trip{Start: base, End: base.Add(10 * time.Minute), StartOdoMi: 100, EndOdoMi: 105, StartSoC: 60, EndSoC: 58}
	plan, err := r2.MakeInsertPlan(v, base.Add(-time.Hour), base.Add(time.Hour), []r2.Trip{trip}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	plan.RepairTag = "r2-odometer"
	var backup []r2.BackupRow
	applyErr := r2.Apply(ctx, run.Pool, plan, rivian.EncodePolyline, func(rs []r2.BackupRow) error { backup = append(backup, rs...); return nil })
	if err := run.Done(applyErr); err != nil {
		t.Fatal(err)
	}
	if applyErr != nil {
		t.Fatalf("insert-only apply as the repair role: %v", applyErr)
	}
	count := func() int {
		var n int
		if err := owner.QueryRowContext(ctx, `SELECT count(*) FROM drives WHERE vehicle_id = $1`, v.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(); n != 1 {
		t.Fatalf("%d drives after apply, want 1", n)
	}
	run2 := open()
	rerr := r2.Restore(ctx, run2.Pool, v, backup)
	if err := run2.Done(rerr); err != nil {
		t.Fatal(err)
	}
	if rerr != nil {
		t.Fatalf("restore as the repair role: %v", rerr)
	}
	if n := count(); n != 0 {
		t.Fatalf("%d drives after restore, want 0", n)
	}
}
