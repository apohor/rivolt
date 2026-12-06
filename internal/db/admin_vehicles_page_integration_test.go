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
