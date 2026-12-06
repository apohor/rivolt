//go:build integration

package db_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/testpg"
)

// The Live feed reads only its window: drives, charges and imports are each an Index Scan of their
// (started_at, id) index under a Limit, with the window as the index condition, never a scan of the table.
func TestAdminActivityPlan(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, testpg.DSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	uid, err := db.EnsureUser(ctx, pool, "activity-plan")
	if err != nil {
		t.Fatal(err)
	}
	var vid string
	if err := pool.QueryRowContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id) VALUES ($1, 'ap-1') RETURNING id`, uid).Scan(&vid); err != nil {
		t.Fatal(err)
	}
	// Mostly history: 3000 of each, one a day back over years, like an imported account.
	for _, q := range []string{
		`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, source)
		  SELECT $1, $2, 'ap-d' || g, now() - g * interval '1 day', now() - g * interval '1 day', 'rivian' FROM generate_series(1, 3000) g`,
		`INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, source)
		  SELECT $1, $2, 'ap-c' || g, now() - g * interval '1 day', now() - g * interval '1 day', 'rivian' FROM generate_series(1, 3000) g`,
		`INSERT INTO imports (user_id, source, filename, started_at)
		  SELECT $1, 'electrafi', 'f' || g, now() - g * interval '1 day' FROM generate_series(1, 3000) g`,
	} {
		args := []any{uid, vid}
		if q[12:19] == "imports" {
			args = args[:1]
		}
		if _, err := pool.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.ExecContext(ctx, `ANALYZE drives; ANALYZE charges; ANALYZE imports; ANALYZE users`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.AdminActivity(ctx, pool, db.TimelineCursor{}, 5); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var raw []byte
	if err := pool.QueryRowContext(ctx, "EXPLAIN (FORMAT JSON) "+db.ActivityQueryForTest(),
		now, 5, "drive", "00000000-0000-0000-0000-000000000000", now.Add(-db.ActivityWindow)).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var plan []struct {
		Plan map[string]any `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"drives": "drives_started_at_id_idx", "charges": "charges_started_at_id_idx", "imports": "imports_started_at_id_idx"}
	found := map[string]bool{}
	var walk func(up, n map[string]any)
	walk = func(up, n map[string]any) {
		if rel, _ := n["Relation Name"].(string); want[rel] != "" {
			found[rel] = true
			if n["Node Type"] != "Index Scan" || n["Index Name"] != want[rel] {
				t.Errorf("%s read by %v %v, want Index Scan on %s", rel, n["Node Type"], n["Index Name"], want[rel])
			}
			if up == nil || up["Node Type"] != "Limit" {
				t.Errorf("%s scan is not under a Limit", rel)
			} else if rows, _ := up["Plan Rows"].(float64); rows > 5 {
				t.Errorf("%s Limit plans %v rows, want at most the page (5)", rel, rows)
			}
			if c, _ := n["Index Cond"].(string); c == "" {
				t.Errorf("%s scan has no index condition", rel)
			}
		}
		kids, _ := n["Plans"].([]any)
		for _, k := range kids {
			walk(n, k.(map[string]any))
		}
	}
	walk(nil, plan[0].Plan)
	for rel := range want {
		if !found[rel] {
			t.Errorf("no scan of %s", rel)
		}
	}
	if t.Failed() {
		t.Logf("plan: %s", raw)
	}
}
