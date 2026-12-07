//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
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
	pageAll := func(limit int) []db.ActivityItem {
		t.Helper()
		var all []db.ActivityItem
		lq := "limit=" + strconv.Itoa(limit)
		q := lq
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
			if len(p.Items) > limit {
				t.Fatalf("limit %d: page of %d", limit, len(p.Items))
			}
			all = append(all, p.Items...)
			if p.Next == nil {
				return all
			}
			if i > 2000 {
				t.Fatal("paging did not end")
			}
			q = lq + "&before=" + url.QueryEscape(*p.Next)
		}
	}
	all := pageAll(2)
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

	// Many entries of several kinds at one instant, so pages split inside the tie: every page size gives
	// the same feed as one big page, each entry once.
	c, err := db.EnsureUser(ctx, pool, "fleet-activity-tie")
	if err != nil {
		t.Fatal(err)
	}
	at := now.Add(-5 * time.Hour)
	exec(`UPDATE users SET created_at = $2 WHERE id = $1`, c, at)
	var vc string
	if err := pool.QueryRowContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id) VALUES ($1, 'ft-1') RETURNING id`, c).Scan(&vc); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		n := strconv.Itoa(i)
		exec(`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, source) VALUES ($1, $2, $3, $4, $4, 'rivian')`, c, vc, "ft-d"+n, at)
		exec(`INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, source) VALUES ($1, $2, $3, $4, $4, 'rivian')`, c, vc, "ft-c"+n, at)
		exec(`INSERT INTO imports (user_id, source, filename, started_at) VALUES ($1, 'electrafi', 'f.csv', $2)`, c, at)
	}
	tied := func(items []db.ActivityItem) []string {
		var out []string
		for _, it := range items {
			if it.UserID == c {
				out = append(out, it.Kind+"/"+it.Key)
			}
		}
		return out
	}
	one := tied(pageAll(100))
	if len(one) != 10 {
		t.Fatalf("one page: %d tied entries, want 10: %v", len(one), one)
	}
	for limit := 1; limit <= 4; limit++ {
		if g := tied(pageAll(limit)); strings.Join(g, ",") != strings.Join(one, ",") {
			t.Fatalf("limit %d: %v, want %v", limit, g, one)
		}
	}

	for _, bad := range []string{"before=nope", "before=" + url.QueryEscape(now.Format(time.RFC3339Nano)+"~admin~"+uuid.NewString()), "before=" + url.QueryEscape(now.Format(time.RFC3339Nano)+"~drive~00000000000000000001")} {
		if code, _ := get(bad); code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400", bad, code)
		}
	}
}

// The fleet Errors summary: per kind, how many accounts (each once) and the latest 20 of them newest first,
// reauth reasons grouped and cut, and no import file name or error text in the body. Counts are read
// before and after seeding, since other tests share the database.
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
	user := func(name string) uuid.UUID {
		t.Helper()
		u, err := db.EnsureUser(ctx, pool, name+"-"+uuid.NewString()[:8])
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	read := func() (map[string]db.FleetErrorKind, string) {
		t.Helper()
		w := httptest.NewRecorder()
		handleAdminFleetErrors(pool)(w, httptest.NewRequest(http.MethodGet, "/fleet/errors", nil))
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d, cache %q", w.Code, w.Header().Get("Cache-Control"))
		}
		var resp struct {
			Kinds []db.FleetErrorKind `json:"kinds"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		by := map[string]db.FleetErrorKind{}
		for _, k := range resp.Kinds {
			by[k.Kind] = k
		}
		for _, want := range []string{"reauth_needed", "no_data", "import_failed", "receipts_failed", "stuck_session"} {
			if _, ok := by[want]; !ok {
				t.Fatalf("kind %s missing: %s", want, w.Body.String())
			}
		}
		return by, w.Body.String()
	}
	before, _ := read()
	now := time.Now().UTC()

	// 22 accounts needing reauth, newer than anything else in the database, at distinct times; the
	// newest has a 1000-character reason.
	var reauth []uuid.UUID // newest first
	for i := 0; i < 22; i++ {
		u := user("fe-reauth")
		reason := "fleet-test reason"
		if i == 0 {
			reason = strings.Repeat("é", 1000)
		}
		exec(`UPDATE users SET needs_reauth = true, needs_reauth_reason = $3, needs_reauth_at = $2 WHERE id = $1`, u, now.Add(time.Hour-time.Duration(i)*time.Minute), reason)
		reauth = append(reauth, u)
	}
	// Failed imports: one account with three (counts once), one with one newer, one only outside the window.
	imp3, imp1, old := user("fe-imp3"), user("fe-imp1"), user("fe-old")
	for i := 0; i < 3; i++ {
		exec(`INSERT INTO imports (user_id, source, filename, started_at, error) VALUES ($1, 'electrafi', 'private-file.csv', $2, 'row 7: secret')`, imp3, now.Add(time.Minute+time.Duration(i)*time.Second))
	}
	exec(`INSERT INTO imports (user_id, source, filename, started_at, error) VALUES ($1, 'electrafi', 'x.csv', $2, 'bad')`, imp1, now.Add(2*time.Minute))
	exec(`INSERT INTO imports (user_id, source, filename, started_at, error) VALUES ($1, 'electrafi', 'x.csv', $2, 'old')`, old, now.Add(-8*24*time.Hour))
	// Receipts: three failing at distinct times, one that succeeded.
	var rcpt []uuid.UUID // newest first
	for i := 0; i < 3; i++ {
		u := user("fe-rcpt")
		exec(`INSERT INTO rivian_receipt_sync (user_id, last_attempt_at, last_error) VALUES ($1, $2, 'upstream 503')`, u, now.Add(time.Hour-time.Duration(i)*time.Minute))
		rcpt = append(rcpt, u)
	}
	exec(`INSERT INTO rivian_receipt_sync (user_id, last_attempt_at, last_success_at) VALUES ($1, $2, $2)`, user("fe-rcpt-ok"), now.Add(2*time.Hour))
	// No data: connected, leased, last data 3 hours ago (past NoDataAfter).
	quiet := user("fe-quiet")
	exec(`INSERT INTO user_secrets (user_id, name, ciphertext, kek_id) VALUES ($1, 'rivian.session', '\x00', 'k')`, quiet)
	rid := "fe-q-" + uuid.NewString()[:8]
	exec(`INSERT INTO vehicles (user_id, rivian_vehicle_id) VALUES ($1, $2)`, quiet, rid)
	exec(`INSERT INTO subscription_leases (vehicle_id, pod_id, expires_at) VALUES ($1, 'pod-q', now() + interval '5 minutes')`, rid)
	exec(`INSERT INTO vehicle_state (vehicle_id, user_id, at, source) VALUES ((SELECT id FROM vehicles WHERE rivian_vehicle_id = $1), $2, now() - interval '3 hours', 'live')`, rid, quiet)
	// Streaming with fresh data: not listed.
	fresh := user("fe-fresh")
	exec(`INSERT INTO user_secrets (user_id, name, ciphertext, kek_id) VALUES ($1, 'rivian.session', '\x00', 'k')`, fresh)
	fid := "fe-f-" + uuid.NewString()[:8]
	exec(`INSERT INTO vehicles (user_id, rivian_vehicle_id) VALUES ($1, $2)`, fresh, fid)
	exec(`INSERT INTO subscription_leases (vehicle_id, pod_id, expires_at) VALUES ($1, 'pod-f', now() + interval '5 minutes')`, fid)
	exec(`INSERT INTO vehicle_state (vehicle_id, user_id, at, source) VALUES ((SELECT id FROM vehicles WHERE rivian_vehicle_id = $1), $2, now() - interval '10 minutes', 'live')`, fid, fresh)
	// Stuck sessions: an open live drive last written 3 h ago (stuckDrive), an open live charge last written 2 h ago
	// and a second one 5 h ago on the same account (stuckCharge: listed once, by its newest), all most recent first.
	// Not stuck: an open drive written 10 minutes ago, a closed drive and a closed charge 3 h old, an imported charge
	// in an open state.
	stuckDrive, stuckCharge, notStuck := user("fe-stuck-drive"), user("fe-stuck-charge"), user("fe-stuck-not")
	vehicleOf := func(u uuid.UUID, rid string) uuid.UUID {
		t.Helper()
		var id uuid.UUID
		if err := pool.QueryRowContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id) VALUES ($1, $2) RETURNING id`, u, rid).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	vd, vc, vn := vehicleOf(stuckDrive, "fe-sd"), vehicleOf(stuckCharge, "fe-sc"), vehicleOf(notStuck, "fe-sn")
	drive := func(u, v uuid.UUID, ext string, ended time.Duration, meta string) {
		t.Helper()
		exec(`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, source, metadata) VALUES ($1, $2, $3, now() - $4::interval - interval '20 minutes', now() - $4::interval, 'live', $5::jsonb)`,
			u, v, ext, fmt.Sprintf("%d seconds", int(ended.Seconds())), meta)
	}
	charge := func(u, v uuid.UUID, ext string, ended time.Duration, source, state string) {
		t.Helper()
		exec(`INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, source, final_state) VALUES ($1, $2, $3, now() - $4::interval - interval '1 hour', now() - $4::interval, $5, $6)`,
			u, v, ext, fmt.Sprintf("%d seconds", int(ended.Seconds())), source, state)
	}
	drive(stuckDrive, vd, "fe-sd1", 3*time.Hour, `{"open": true}`)
	charge(stuckCharge, vc, "fe-sc1", 2*time.Hour, "live", "charging_active")
	charge(stuckCharge, vc, "fe-sc2", 5*time.Hour, "live", "waiting_on_charger")
	drive(notStuck, vn, "fe-sn1", 10*time.Minute, `{"open": true}`)
	drive(notStuck, vn, "fe-sn2", 3*time.Hour+time.Minute, `{}`)
	charge(notStuck, vn, "fe-sn3", 4*time.Hour, "live", "charging_complete")
	charge(notStuck, vn, "fe-sn4", 6*time.Hour, "rivian", "charging_active")

	by, body := read()
	for _, leak := range []string{"private-file", "row 7", "upstream 503", "x.csv"} {
		if strings.Contains(body, leak) {
			t.Fatalf("body leaks %q: %s", leak, body)
		}
	}
	for kind, want := range map[string]int{"reauth_needed": 22, "import_failed": 2, "receipts_failed": 3, "no_data": 1, "stuck_session": 2} {
		if got := by[kind].Count - before[kind].Count; got != want {
			t.Errorf("%s count grew by %d, want %d", kind, got, want)
		}
	}
	ids := func(kind string) string {
		var out []string
		for _, u := range by[kind].UserIDs {
			out = append(out, u.String())
		}
		return strings.Join(out, ",")
	}
	join := func(us []uuid.UUID) string {
		var out []string
		for _, u := range us {
			out = append(out, u.String())
		}
		return strings.Join(out, ",")
	}
	if got := by["reauth_needed"].UserIDs; len(got) != db.FleetErrorSample {
		t.Errorf("reauth_needed lists %d accounts, want %d", len(got), db.FleetErrorSample)
	}
	if want := join(reauth[:db.FleetErrorSample]); ids("reauth_needed") != want {
		t.Errorf("reauth_needed ids %s, want newest first %s", ids("reauth_needed"), want)
	}
	if want := join(rcpt); !strings.HasPrefix(ids("receipts_failed"), want) {
		t.Errorf("receipts_failed ids %s, want newest first %s", ids("receipts_failed"), want)
	}
	if want := join([]uuid.UUID{imp1, imp3}); !strings.HasPrefix(ids("import_failed"), want) {
		t.Errorf("import_failed ids %s, want %s first, each once", ids("import_failed"), want)
	}
	if slices.Contains(by["import_failed"].UserIDs, old) {
		t.Error("an import failure older than the window is listed")
	}
	if !slices.Contains(by["no_data"].UserIDs, quiet) {
		t.Errorf("no_data does not list the quiet account: %v", by["no_data"].UserIDs)
	}
	if slices.Contains(by["no_data"].UserIDs, fresh) {
		t.Error("no_data lists an account whose data is 10 minutes old")
	}
	if !strings.Contains(body, `"stuck_after_minutes":90`) {
		t.Errorf("no stuck_after_minutes: %s", body)
	}
	if want := join([]uuid.UUID{stuckCharge, stuckDrive}); ids("stuck_session") != want {
		t.Errorf("stuck_session ids %s, want most recent first, each once: %s", ids("stuck_session"), want)
	}
	var long, short int
	for _, r := range by["reauth_needed"].Reasons {
		switch {
		case strings.HasPrefix(r.Reason, "éé"):
			long = r.Count
			if n := len([]rune(r.Reason)); n != 300 || !strings.HasSuffix(r.Reason, "…") {
				t.Errorf("long reason is %d runes, want cut to 300 ending in …", n)
			}
		case r.Reason == "fleet-test reason":
			short = r.Count
		}
	}
	if long != 1 || short < 21 {
		t.Errorf("reasons long=%d short=%d, want 1 and at least 21: %+v", long, short, by["reauth_needed"].Reasons)
	}
}

// Streaming by pod: each running pod (lease_pods seen in the last two minutes) with its vehicle and account leases,
// how many it took in the last hour, a pod that holds leases without a lease_pods row (vehicles, or account groups
// only), a pod whose row stopped renewing but still holds a lease marked stale, a pod long gone left out even with
// an expired account lease, the
// vehicles whose lease ran out in the last hour and nobody took counted as unheld, and no vehicle or account id in
// the body.
func TestAdminFleetPods(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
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
	// pod-a: running, 3 vehicles (1 taken 10 min ago, 1 renewed late), 2 account groups. pod-b: running, draining, nothing held.
	// pod-c: holds 1 vehicle but never registered. pod-gone: last seen 10 minutes ago, only expired leases: not listed.
	// pod-stale: last seen 10 minutes ago, still holds 1 vehicle: listed, stale. pod-acct: no row, 1 account group only.
	exec(`INSERT INTO lease_pods (pod_id, generation, started_at, seen_at, draining) VALUES
	        ('pod-a', 'gen-7', now() - interval '2 hours', now() - interval '5 seconds', false),
	        ('pod-b', 'gen-7', now() - interval '1 hour', now() - interval '20 seconds', true),
	        ('pod-gone', 'gen-6', now() - interval '1 day', now() - interval '10 minutes', false),
	        ('pod-stale', 'gen-6', now() - interval '1 day', now() - interval '10 minutes', false)`)
	exec(`INSERT INTO subscription_leases (vehicle_id, pod_id, acquired_at, renewed_at, expires_at) VALUES
	        ('veh-secret-1', 'pod-a', now() - interval '3 hours', now() - interval '10 seconds', now() + interval '1 minute'),
	        ('veh-secret-2', 'pod-a', now() - interval '3 hours', now() - interval '70 seconds', now() + interval '50 seconds'),
	        ('veh-secret-3', 'pod-a', now() - interval '10 minutes', now() - interval '5 seconds', now() + interval '1 minute'),
	        ('veh-secret-4', 'pod-c', now() - interval '5 hours', now() - interval '5 seconds', now() + interval '1 minute'),
	        ('veh-secret-5', 'pod-gone', now() - interval '5 hours', now() - interval '20 minutes', now() - interval '15 minutes'),
	        ('veh-secret-6', 'pod-gone', now() - interval '5 hours', now() - interval '3 hours', now() - interval '2 hours'),
	        ('veh-secret-7', 'pod-stale', now() - interval '5 hours', now() - interval '5 seconds', now() + interval '1 minute')`)
	g1, g2, g3, g4 := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO account_leases (group_id, pod_id, epoch, acquired_at, renewed_at, expires_at) VALUES
	        ($1, 'pod-a', 1, now(), now(), now() + interval '1 minute'),
	        ($2, 'pod-a', 2, now(), now(), now() + interval '1 minute'),
	        (gen_random_uuid(), NULL, 3, now(), now(), now() + interval '1 minute'),
	        ($3, 'pod-gone', 4, now() - interval '1 hour', now() - interval '20 minutes', now() - interval '10 minutes'),
	        ($4, 'pod-acct', 5, now(), now(), now() + interval '1 minute')`, g1, g2, g3, g4)

	w := httptest.NewRecorder()
	handleAdminFleetPods(pool)(w, httptest.NewRequest(http.MethodGet, "/fleet/pods", nil))
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	body := w.Body.String()
	for _, leak := range []string{"veh-secret", g1.String(), g2.String(), g3.String(), g4.String()} {
		if strings.Contains(body, leak) {
			t.Fatalf("body holds %q: %s", leak, body)
		}
	}
	var got struct {
		Pods   []db.AdminPod `json:"pods"`
		Unheld int           `json:"unheld"`
		Seen   int           `json:"seen_within_seconds"`
		Moved  int           `json:"moved_within_hours"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Unheld != 1 || got.Seen != 120 || got.Moved != 1 {
		t.Fatalf("unheld %d seen %d moved %d", got.Unheld, got.Seen, got.Moved)
	}
	names := []string{}
	for _, p := range got.Pods {
		names = append(names, p.Pod)
	}
	if strings.Join(names, ",") != "pod-a,pod-c,pod-stale,pod-acct,pod-b" {
		t.Fatalf("pods %v", names)
	}
	a, c, st, ac, b := got.Pods[0], got.Pods[1], got.Pods[2], got.Pods[3], got.Pods[4]
	// veh-secret-2 was renewed 70 s ago and expires in 50 s: past half its 120 s lifetime, so late.
	if a.Vehicles != 3 || a.Accounts != 2 || a.MovedIn != 1 || a.Generation != "gen-7" || a.SeenAt == nil || a.StartedAt == nil || a.Draining || a.Late != 1 {
		t.Fatalf("pod-a %+v", a)
	}
	if a.Stale || b.Stale || c.Stale || ac.Stale {
		t.Fatalf("stale on a fresh or unregistered pod: %+v", got.Pods)
	}
	if st.Vehicles != 1 || st.Accounts != 0 || !st.Stale || st.SeenAt == nil || st.Generation != "gen-6" {
		t.Fatalf("pod-stale %+v", st)
	}
	if ac.Vehicles != 0 || ac.Accounts != 1 || ac.SeenAt != nil {
		t.Fatalf("pod-acct %+v", ac)
	}
	if c.Vehicles != 1 || c.SeenAt != nil || c.Generation != "" || c.MovedIn != 0 {
		t.Fatalf("pod-c %+v", c)
	}
	if b.Vehicles != 0 || b.Accounts != 0 || !b.Draining || b.SeenAt == nil || b.Late != 0 || c.Late != 0 {
		t.Fatalf("pod-b %+v", b)
	}
}
