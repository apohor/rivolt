//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/db"
)

// The fleet Live feed: every account's signups, drives, charges and imports of the last 24 h, newest first,
// paged without gaps or repeats (also through equal times), nothing older than the window, and no file name,
// energy, money, VIN or location in the body.
func TestAdminFleetActivity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	a, err := db.EnsureUser(ctx, pool, "fleet-activity-a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := db.EnsureUser(ctx, pool, "fleet-activity-b")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	exec(`UPDATE users SET created_at = $2 WHERE id = $1`, a, now.Add(-10*time.Hour))
	exec(`UPDATE users SET created_at = $2 WHERE id = $1`, b, now.Add(-30*time.Hour)) // outside the window
	var va, vb string
	if err := pool.QueryRowContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model, vin) VALUES ($1, 'fa-1', 'R1T', '7FCTGAAL0SN099991') RETURNING id`, a).Scan(&va); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRowContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model) VALUES ($1, 'fb-1', 'R1S') RETURNING id`, b).Scan(&vb); err != nil {
		t.Fatal(err)
	}
	tie := now.Add(-3 * time.Hour)
	exec(`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, distance_mi, source) VALUES ($1, $2, 'fa-d1', $3, $4, 12.5, 'rivian')`, a, va, tie, tie.Add(30*time.Minute))
	exec(`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, distance_mi, source) VALUES ($1, $2, 'fb-d1', $3, $4, 3, 'rivian')`, b, vb, tie, tie.Add(5*time.Minute))
	exec(`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, distance_mi, source) VALUES ($1, $2, 'fb-d0', $3, $4, 3, 'rivian')`, b, vb, now.Add(-25*time.Hour), now.Add(-25*time.Hour))
	exec(`INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, energy_added_kwh, source, final_state, cost, currency, lat, lon)
	      VALUES ($1, $2, 'fa-c1', $3, $4, 40.04, 'rivian', 'complete', 12.34, 'USD', 40.123456, -105.654321)`, a, va, now.Add(-2*time.Hour), now.Add(-time.Hour))
	exec(`INSERT INTO imports (user_id, source, filename, started_at, finished_at, error) VALUES ($1, 'electrafi', 'secret-name.csv', $2, $2, 'bad header')`, b, now.Add(-time.Hour))

	h := handleAdminFleetActivity(pool)
	get := func(q string) (int, string) {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodGet, "/fleet/activity?"+q, nil))
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("no no-store")
		}
		return w.Code, w.Body.String()
	}
	type page struct {
		Items []db.ActivityItem `json:"items"`
		Next  *string           `json:"next_before"`
	}
	var all []db.ActivityItem
	q := "limit=2"
	for i := 0; ; i++ {
		code, body := get(q)
		if code != http.StatusOK {
			t.Fatalf("status %d: %s", code, body)
		}
		for _, leak := range []string{"secret-name", "40.04", "12.34", "USD", "7FCTGAAL", "40.12", "105.65", "bad header"} {
			if strings.Contains(body, leak) {
				t.Fatalf("body leaks %q: %s", leak, body)
			}
		}
		var p page
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			t.Fatal(err)
		}
		all = append(all, p.Items...)
		if p.Next == nil || i > 500 {
			break
		}
		q = "limit=2&before=" + url.QueryEscape(*p.Next)
	}
	seen := map[string]bool{}
	for i, it := range all {
		k := it.Kind + "/" + it.Key
		if seen[k] {
			t.Fatalf("%s repeated", k)
		}
		seen[k] = true
		if i > 0 && it.At.After(all[i-1].At) {
			t.Fatalf("not newest first at %d", i)
		}
		if it.At.Before(now.Add(-db.ActivityWindow - time.Minute)) {
			t.Fatalf("%s older than the window: %s", k, it.At)
		}
	}
	var mine []string
	for _, it := range all {
		if it.UserID == a || it.UserID == b {
			who := "a"
			if it.UserID == b {
				who = "b"
			}
			mine = append(mine, it.Kind+":"+who)
		}
	}
	// a's charge (2 h), b's import (1 h), the two drives at the same time (3 h), a's signup (10 h);
	// b's signup and b's 25 h drive are outside the window.
	want := []string{"import:b", "charge:a", "drive:?", "drive:?", "signup:a"}
	if len(mine) != len(want) {
		t.Fatalf("got %v, want %v", mine, want)
	}
	for i, w := range want {
		if !strings.HasSuffix(w, "?") && mine[i] != w {
			t.Fatalf("got %v, want %v", mine, want)
		}
	}
	if !slices.Contains(mine, "drive:a") || !slices.Contains(mine, "drive:b") {
		t.Fatalf("a tied drive was skipped: %v", mine)
	}

	for _, bad := range []string{"before=nope", "before=" + url.QueryEscape(now.Format(time.RFC3339Nano)+"~admin~00000000000000000001"), "before=" + url.QueryEscape(now.Format(time.RFC3339Nano)+"~drive~00000000000000000001")} {
		if code, _ := get(bad); code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400", bad, code)
		}
	}
}

// The fleet Errors summary: counts and the latest affected accounts per kind, reauth reasons grouped, and
// no import file name or error text in the body.
func TestAdminFleetErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	reauth, err := db.EnsureUser(ctx, pool, "fleet-errors-reauth")
	if err != nil {
		t.Fatal(err)
	}
	imp, err := db.EnsureUser(ctx, pool, "fleet-errors-import")
	if err != nil {
		t.Fatal(err)
	}
	old, err := db.EnsureUser(ctx, pool, "fleet-errors-old-import")
	if err != nil {
		t.Fatal(err)
	}
	rcpt, err := db.EnsureUser(ctx, pool, "fleet-errors-receipts")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	exec(`UPDATE users SET needs_reauth = true, needs_reauth_reason = 'fleet-test reason', needs_reauth_at = $2 WHERE id = $1`, reauth, now.Add(time.Hour))
	exec(`INSERT INTO imports (user_id, source, filename, started_at, error) VALUES ($1, 'electrafi', 'private-file.csv', $2, 'row 7: secret')`, imp, now.Add(time.Minute))
	exec(`INSERT INTO imports (user_id, source, filename, started_at, error) VALUES ($1, 'electrafi', 'x.csv', $2, 'old')`, old, now.Add(-8*24*time.Hour))
	exec(`INSERT INTO rivian_receipt_sync (user_id, last_attempt_at, last_error) VALUES ($1, $2, 'upstream 503')`, rcpt, now.Add(time.Minute))

	w := httptest.NewRecorder()
	handleAdminFleetErrors(pool)(w, httptest.NewRequest(http.MethodGet, "/fleet/errors", nil))
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d, cache %q", w.Code, w.Header().Get("Cache-Control"))
	}
	body := w.Body.String()
	for _, leak := range []string{"private-file", "row 7", "upstream 503", "x.csv"} {
		if strings.Contains(body, leak) {
			t.Fatalf("body leaks %q: %s", leak, body)
		}
	}
	var resp struct {
		Kinds []db.FleetErrorKind `json:"kinds"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatal(err)
	}
	by := map[string]db.FleetErrorKind{}
	for _, k := range resp.Kinds {
		by[k.Kind] = k
		if len(k.UserIDs) > db.FleetErrorSample || len(k.UserIDs) > k.Count {
			t.Fatalf("%s: %d ids for count %d", k.Kind, len(k.UserIDs), k.Count)
		}
	}
	for _, want := range []string{"reauth_needed", "no_data", "import_failed", "receipts_failed"} {
		if _, ok := by[want]; !ok {
			t.Fatalf("kind %s missing: %s", want, body)
		}
	}
	first := func(kind string, u uuid.UUID) {
		t.Helper()
		ids := by[kind].UserIDs
		if len(ids) == 0 || ids[0] != u {
			t.Fatalf("%s: want %s first, got %v", kind, u, ids)
		}
	}
	first("reauth_needed", reauth)
	first("import_failed", imp)
	first("receipts_failed", rcpt)
	if slices.Contains(by["import_failed"].UserIDs, old) {
		t.Fatal("an import failure older than the window is listed")
	}
	found := false
	for _, r := range by["reauth_needed"].Reasons {
		if r.Reason == "fleet-test reason" && r.Count >= 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("reauth reason not grouped: %+v", by["reauth_needed"].Reasons)
	}
}
