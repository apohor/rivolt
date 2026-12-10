//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/flags"
)

// The fleet Vehicles list: newest first, paged without gaps, each filter picks the right vehicles, the
// columns say who streams it, how fresh its data is, whether it is driving or charging now, its power state
// and whether it is sleep-safe, and no VIN or location is in the body. The first page carries the fleet's
// streaming / driving / charging counts.
func TestAdminVehiclesList(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	owner, err := db.EnsureUser(ctx, pool, "vehicles-owner")
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	ids := map[string]string{}
	for i, rid := range []string{"fl-a", "fl-b", "fl-c", "fl-d"} {
		var id string
		if err := pool.QueryRowContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model, model_year, vin, created_at) VALUES ($1, $2, 'R1S', 2025, $3, $4) RETURNING id`,
			owner, rid, "7FCTGAAL0SN00000"+string(rune('0'+i)), now.Add(-time.Duration(4-i)*time.Hour)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[rid] = id
	}
	// fl-a is also linked to a second account (one Rivian vehicle, two vehicle rows): the Streaming filter lists both
	// rows, so the header's streaming count must count both too.
	coOwner, err := db.EnsureUser(ctx, pool, "vehicles-co-owner")
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO vehicles (user_id, rivian_vehicle_id, model, model_year, vin, created_at) VALUES ($1, 'fl-a', 'R1S', 2025, '7FCTGAAL0SN000009', $2)`, coOwner, now.Add(-10*time.Hour))
	// a: streamed, fresh data, driving now (an open live drive written a minute ago). b: streamed, data 2 days
	// old (quiet), asleep, and an open live charge last written 30 minutes ago (a stalled feed: not charging now).
	// c: charging now (an open live charge written a minute ago), and a fresh drive that is closed (not driving).
	// d: sleep-safe, and an open live drive last written 20 minutes ago (not driving now).
	exec(`INSERT INTO subscription_leases (vehicle_id, pod_id, expires_at) VALUES ('fl-a', 'pod-1', now() + interval '1 minute'), ('fl-b', 'pod-2', now() + interval '1 minute')`)
	exec(`INSERT INTO vehicle_state (vehicle_id, user_id, at, source, lat, lon, power_state) VALUES ($1, $2, $3, 'live', 40.123456, -105.654321, 'go')`, ids["fl-a"], owner, now.Add(-time.Minute))
	exec(`INSERT INTO vehicle_state (vehicle_id, user_id, at, source, power_state) VALUES ($1, $2, $3, 'live', 'sleep')`, ids["fl-b"], owner, now.Add(-48*time.Hour))
	exec(`INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, source, final_state) VALUES ($1, $2, 'fl-c1', $3, $4, 'live', 'charging_active')`, owner, ids["fl-c"], now.Add(-time.Hour), now.Add(-time.Minute))
	exec(`INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, source, final_state) VALUES ($1, $2, 'fl-b1', $3, $4, 'live', 'charging_active')`, owner, ids["fl-b"], now.Add(-time.Hour), now.Add(-30*time.Minute))
	drive := func(vid, ext string, ended time.Time, open bool) {
		t.Helper()
		meta := `{}`
		if open {
			meta = `{"open": true}`
		}
		exec(`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, source, metadata) VALUES ($1, $2, $3, $4, $5, 'live', $6::jsonb)`,
			owner, vid, ext, ended.Add(-10*time.Minute), ended, meta)
	}
	drive(ids["fl-a"], "fl-a1", now.Add(-time.Minute), true)
	drive(ids["fl-c"], "fl-c2", now.Add(-time.Minute), false)
	drive(ids["fl-d"], "fl-d1", now.Add(-20*time.Minute), true)
	// e: its lease expired, and a charge in a charging state that came from an import, not live: neither
	// streaming nor an open charge.
	var ve string
	if err := pool.QueryRowContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model, created_at) VALUES ($1, 'fl-e', 'R1T', $2) RETURNING id`,
		owner, now.Add(-5*time.Hour)).Scan(&ve); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO subscription_leases (vehicle_id, pod_id, expires_at) VALUES ('fl-e', 'pod-9', now() - interval '1 minute')`)
	exec(`INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, source, final_state) VALUES ($1, $2, 'fl-e1', $3, $3, 'rivian', 'charging_active')`, owner, ve, now.Add(-time.Hour))
	fs, err := flags.OpenStore(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.SetIfUnchanged(ctx, flags.SleepSafeName, json.RawMessage(`{"vehicles":["fl-d"]}`), "t", time.Time{}, 0); err != nil {
		t.Fatal(err)
	}

	h := handleAdminVehicles(pool, fs)
	list := func(query string) (int, db.AdminVehiclesPage, string) {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodGet, "/vehicles?"+query, nil))
		var p db.AdminVehiclesPage
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("no no-store")
		}
		return w.Code, p, w.Body.String()
	}
	mine := func(p db.AdminVehiclesPage) []string {
		var out []string
		for _, v := range p.Vehicles {
			if v.UserID == owner {
				out = append(out, v.RivianID)
			}
		}
		return out
	}
	// Paging, two at a time, newest first.
	var all []db.AdminVehicleRow
	q := "limit=2"
	for i := 0; i < 10; i++ {
		code, p, body := list(q)
		if code != 200 {
			t.Fatalf("list %d %s", code, body)
		}
		for _, leak := range []string{"7FCTGAAL", "40.12", "105.65"} {
			if strings.Contains(body, leak) {
				t.Fatalf("list holds %q", leak)
			}
		}
		for _, v := range p.Vehicles {
			if v.UserID == owner {
				all = append(all, v)
			}
		}
		if p.Next == "" {
			break
		}
		q = "limit=2&after=" + p.Next
	}
	got := []string{}
	byID := map[string]db.AdminVehicleRow{}
	for _, v := range all {
		got = append(got, v.RivianID)
		byID[v.RivianID] = v
	}
	if strings.Join(got, ",") != "fl-d,fl-c,fl-b,fl-a,fl-e" {
		t.Fatalf("order %v", got)
	}
	if a := byID["fl-a"]; !a.Streaming || a.Pod != "pod-1" || a.Quiet || a.LastDataAt == nil || a.OpenCharge || !a.Driving || a.PowerState != "go" || a.SleepSafe {
		t.Fatalf("a %+v", a)
	}
	if b := byID["fl-b"]; !b.Streaming || !b.Quiet || b.OpenCharge || b.Driving || b.PowerState != "sleep" {
		t.Fatalf("b %+v", b)
	}
	if c := byID["fl-c"]; c.Streaming || !c.OpenCharge || c.Driving || c.LastDataAt != nil || c.PowerState != "" {
		t.Fatalf("c %+v", c)
	}
	if d := byID["fl-d"]; !d.SleepSafe || d.Streaming || d.Driving || d.OpenCharge {
		t.Fatalf("d %+v", d)
	}
	if e := byID["fl-e"]; e.Streaming || e.Pod != "" || e.OpenCharge || e.Driving || e.Quiet {
		t.Fatalf("e %+v", e)
	}
	for filter, want := range map[string]string{"streaming": "fl-b,fl-a", "quiet": "fl-b", "charging": "fl-c", "driving": "fl-a", "all": "fl-d,fl-c,fl-b,fl-a,fl-e"} {
		_, p, _ := list("filter=" + filter)
		if g := strings.Join(mine(p), ","); g != want {
			t.Fatalf("filter %s: %s, want %s", filter, g, want)
		}
	}
	// The header counts: on the first page only, and equal to what each filter lists across every owner.
	_, first, _ := list("limit=1")
	if first.Now == nil || first.Next == "" {
		t.Fatalf("first page: now %+v next %q", first.Now, first.Next)
	}
	if _, second, _ := list("limit=1&after=" + first.Next); second.Now != nil {
		t.Fatalf("second page carries counts %+v", second.Now)
	}
	fleetCount := func(filter string) int {
		n := 0
		q := "limit=100&filter=" + filter
		for {
			_, p, _ := list(q)
			n += len(p.Vehicles)
			if p.Next == "" {
				return n
			}
			q = "limit=100&filter=" + filter + "&after=" + p.Next
		}
	}
	if g := (db.AdminFleetNow{Streaming: fleetCount("streaming"), Driving: fleetCount("driving"), Charging: fleetCount("charging"), Quiet: fleetCount("quiet"), QuietAfterHours: 2}); *first.Now != g || g.Streaming < 3 || g.Driving < 1 || g.Charging < 1 || g.Quiet < 1 {
		t.Fatalf("counts %+v, filters list %+v", *first.Now, g)
	}
	for _, bad := range []string{"filter=moon", "after=not-a-cursor"} {
		if code, _, _ := list(bad); code != 400 {
			t.Fatalf("%s: %d", bad, code)
		}
	}

	// Equal created_at across page boundaries: every page size returns the same order as one big page,
	// each vehicle once.
	tie, err := db.EnsureUser(ctx, pool, "vehicles-tie")
	if err != nil {
		t.Fatal(err)
	}
	same := now.Add(-time.Hour).Add(-30 * time.Minute)
	for i := 0; i < 5; i++ {
		exec(`INSERT INTO vehicles (user_id, rivian_vehicle_id, created_at) VALUES ($1, $2, $3)`, tie, "tie-"+string(rune('a'+i)), same)
	}
	ties := func(limit string) []string {
		var out []string
		q := "limit=" + limit
		for i := 0; i < 200; i++ {
			code, p, body := list(q)
			if code != 200 {
				t.Fatalf("tie page %d %s", code, body)
			}
			for _, v := range p.Vehicles {
				if v.UserID == tie {
					out = append(out, v.ID.String())
				}
			}
			if p.Next == "" {
				return out
			}
			q = "limit=" + limit + "&after=" + p.Next
		}
		t.Fatal("tie paging did not end")
		return nil
	}
	one := ties("100")
	if len(one) != 5 {
		t.Fatalf("one page: %d tied vehicles, want 5", len(one))
	}
	for _, limit := range []string{"1", "2", "3"} {
		if g := ties(limit); strings.Join(g, ",") != strings.Join(one, ",") {
			t.Fatalf("limit %s: %v, want %v", limit, g, one)
		}
	}
}
