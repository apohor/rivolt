//go:build integration

package db_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/testpg"
)

// The Vehicles page reads only its rows: the page is a Limit over an Index Scan of vehicles_created_at_id_idx,
// with the cursor as the index condition, so a page never scans or sorts the whole vehicles table.
func TestAdminVehiclesPagePlan(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, testpg.DSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	uid, err := db.EnsureUser(ctx, pool, "vehicles-plan")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, created_at)
		SELECT $1, 'plan-' || g, now() - g * interval '1 minute' FROM generate_series(1, 2000) g`, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `ANALYZE vehicles`); err != nil {
		t.Fatal(err)
	}
	page, err := db.ListVehiclesPageForAdmin(ctx, pool, db.AdminVehiclesAll, "", 2, nil)
	if err != nil || page.Next == "" {
		t.Fatalf("first page: %v %+v", err, page)
	}
	for _, after := range []string{"", page.Next} {
		q, args, err := db.AdminVehiclesQueryForTest(after, 2)
		if err != nil {
			t.Fatal(err)
		}
		var raw []byte
		if err := pool.QueryRowContext(ctx, "EXPLAIN (FORMAT JSON) "+q, args...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plan []struct {
			Plan map[string]any `json:"Plan"`
		}
		if err := json.Unmarshal(raw, &plan); err != nil {
			t.Fatal(err)
		}
		// Find the scan of vehicles and the node right above it.
		var parent, scan map[string]any
		var walk func(up, n map[string]any)
		walk = func(up, n map[string]any) {
			if n["Relation Name"] == "vehicles" && scan == nil {
				parent, scan = up, n
			}
			kids, _ := n["Plans"].([]any)
			for _, k := range kids {
				walk(n, k.(map[string]any))
			}
		}
		walk(nil, plan[0].Plan)
		if scan == nil {
			t.Fatalf("after=%q: no vehicles scan: %s", after, raw)
		}
		if scan["Node Type"] != "Index Scan" || scan["Index Name"] != "vehicles_created_at_id_idx" {
			t.Fatalf("after=%q: vehicles read by %v %v, want Index Scan on vehicles_created_at_id_idx: %s", after, scan["Node Type"], scan["Index Name"], raw)
		}
		if parent == nil || parent["Node Type"] != "Limit" {
			t.Fatalf("after=%q: vehicles scan is not under a Limit: %s", after, raw)
		}
		if rows, _ := parent["Plan Rows"].(float64); rows != 3 {
			t.Fatalf("after=%q: the Limit plans %v rows, want 3 (the page of 2 plus one): %s", after, rows, raw)
		}
		cond, _ := scan["Index Cond"].(string)
		if after != "" && !strings.Contains(cond, "created_at") {
			t.Fatalf("after=%q: the cursor is not the index condition (%q): %s", after, cond, raw)
		}
	}
}

// "Driving now" and "charging now" read a small index range, never every drive or charge: with many old drives and
// charges on file, the driving and charging filters' plans hold no sequential scan of drives or charges, and drives
// is read through the partial index of open rows, drives_open_live_idx.
func TestAdminVehiclesLivePlan(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, testpg.DSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	uid, err := db.EnsureUser(ctx, pool, "vehicles-live-plan")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO vehicles (user_id, rivian_vehicle_id, created_at) SELECT $1, 'live-plan-' || g, now() - g * interval '1 minute' FROM generate_series(1, 500) g`,
		`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, source)
		   SELECT $1, v.id, v.rivian_vehicle_id || '-' || k, now() - k * interval '1 day' - interval '1 hour', now() - k * interval '1 day', 'live'
		     FROM vehicles v CROSS JOIN generate_series(1, 40) k WHERE v.user_id = $1`,
		`INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, source, final_state)
		   SELECT $1, v.id, v.rivian_vehicle_id || '-c' || k, now() - k * interval '1 day' - interval '1 hour', now() - k * interval '1 day', 'live', 'charging_complete'
		     FROM vehicles v CROSS JOIN generate_series(1, 40) k WHERE v.user_id = $1`,
	} {
		if _, err := pool.ExecContext(ctx, q, uid); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.ExecContext(ctx, `ANALYZE vehicles; ANALYZE drives; ANALYZE charges`); err != nil {
		t.Fatal(err)
	}
	for _, f := range []db.AdminVehicleFilter{db.AdminVehiclesDriving, db.AdminVehiclesCharging, db.AdminVehiclesAll} {
		q, args, err := db.AdminVehiclesFilterQueryForTest(f, 50)
		if err != nil {
			t.Fatal(err)
		}
		var raw []byte
		if err := pool.QueryRowContext(ctx, "EXPLAIN (FORMAT JSON) "+q, args...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plan []struct {
			Plan map[string]any `json:"Plan"`
		}
		if err := json.Unmarshal(raw, &plan); err != nil {
			t.Fatal(err)
		}
		drivesIdx := false
		var walk func(n map[string]any)
		walk = func(n map[string]any) {
			rel, _ := n["Relation Name"].(string)
			if (rel == "drives" || rel == "charges") && n["Node Type"] == "Seq Scan" {
				t.Fatalf("filter %s: sequential scan of %s: %s", f, rel, raw)
			}
			if rel == "drives" && n["Index Name"] == "drives_open_live_idx" {
				drivesIdx = true
			}
			kids, _ := n["Plans"].([]any)
			for _, k := range kids {
				walk(k.(map[string]any))
			}
		}
		walk(plan[0].Plan)
		if !drivesIdx {
			t.Fatalf("filter %s: drives not read through drives_open_live_idx: %s", f, raw)
		}
	}
}

// Stuck sessions read only the open rows: with many closed drives on file the plan reads drives through the partial
// index of open rows (drives_open_live_idx, whose predicate the query repeats) and scans neither drives nor charges.
func TestStuckSessionsPlan(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, testpg.DSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	uid, err := db.EnsureUser(ctx, pool, "stuck-plan")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO vehicles (user_id, rivian_vehicle_id) SELECT $1, 'stuck-plan-' || g FROM generate_series(1, 300) g`,
		`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, source)
		   SELECT $1, v.id, v.rivian_vehicle_id || '-' || k, now() - k * interval '1 day' - interval '1 hour', now() - k * interval '1 day', 'live'
		     FROM vehicles v CROSS JOIN generate_series(1, 60) k WHERE v.user_id = $1`,
		`INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, source, final_state)
		   SELECT $1, v.id, v.rivian_vehicle_id || '-c' || k, now() - k * interval '1 day' - interval '1 hour', now() - k * interval '1 day', 'live', 'charging_complete'
		     FROM vehicles v CROSS JOIN generate_series(1, 60) k WHERE v.user_id = $1`,
	} {
		if _, err := pool.ExecContext(ctx, q, uid); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.ExecContext(ctx, `ANALYZE drives; ANALYZE charges`); err != nil {
		t.Fatal(err)
	}
	count, users := db.StuckSessionsQueriesForTest()
	for _, c := range []struct {
		q    string
		args []any
	}{{count, []any{"5400 seconds"}}, {users, []any{20, "5400 seconds"}}} {
		var raw []byte
		if err := pool.QueryRowContext(ctx, "EXPLAIN (FORMAT JSON) "+c.q, c.args...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plan []struct {
			Plan map[string]any `json:"Plan"`
		}
		if err := json.Unmarshal(raw, &plan); err != nil {
			t.Fatal(err)
		}
		openIdx := false
		var walk func(n map[string]any)
		walk = func(n map[string]any) {
			rel, _ := n["Relation Name"].(string)
			if (rel == "drives" || rel == "charges") && n["Node Type"] == "Seq Scan" {
				t.Fatalf("sequential scan of %s: %s", rel, raw)
			}
			if n["Index Name"] == "drives_open_live_idx" { // an Index Scan of drives, or the Bitmap Index Scan under its Bitmap Heap Scan
				openIdx = true
			}
			kids, _ := n["Plans"].([]any)
			for _, k := range kids {
				walk(k.(map[string]any))
			}
		}
		walk(plan[0].Plan)
		if !openIdx {
			t.Fatalf("drives not read through drives_open_live_idx: %s", raw)
		}
	}
}

// The Vehicles header's streaming count probes vehicles once per live lease through vehicles_rivian_vehicle_id_idx
// (0141): with many vehicles on file and a few streamed, the plan never scans vehicles.
func TestFleetNowStreamingPlan(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, testpg.DSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	uid, err := db.EnsureUser(ctx, pool, "fleet-now-plan")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id) SELECT $1, 'fleet-now-' || g FROM generate_series(1, 20000) g`, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO subscription_leases (vehicle_id, pod_id, expires_at)
	    SELECT 'fleet-now-' || g, 'pod-a', now() + interval '1 minute' FROM generate_series(1, 5) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `ANALYZE vehicles; ANALYZE subscription_leases`); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := pool.QueryRowContext(ctx, "EXPLAIN (FORMAT JSON) "+db.FleetNowQueryForTest(), "900 seconds", "7200 seconds").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var plan []struct {
		Plan map[string]any `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}
	idx := false
	var walk func(n map[string]any)
	walk = func(n map[string]any) {
		if n["Relation Name"] == "vehicles" && n["Node Type"] == "Seq Scan" {
			t.Fatalf("sequential scan of vehicles: %s", raw)
		}
		if n["Index Name"] == "vehicles_rivian_vehicle_id_idx" {
			idx = true
		}
		kids, _ := n["Plans"].([]any)
		for _, k := range kids {
			walk(k.(map[string]any))
		}
	}
	walk(plan[0].Plan)
	if !idx {
		t.Fatalf("vehicles not read through vehicles_rivian_vehicle_id_idx: %s", raw)
	}
}
