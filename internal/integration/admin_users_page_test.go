//go:build integration

package integration_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/db"
)

// The admin Users list pages, filters and counts in the database. First the
// rules on a few hand-made users (each filter, the search, keyset paging with
// no row twice or missed, lookup by id), then the same queries against a
// large seeded table, each held to a time bound.
func TestAdminUsersPage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, startPostgres(ctx, t))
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
	exec(`SELECT rivolt_ensure_vehicle_state_partition(now())`)

	mk := func(name string, age time.Duration) uuid.UUID {
		t.Helper()
		id, err := db.EnsureUser(ctx, pool, name)
		if err != nil {
			t.Fatal(err)
		}
		exec(`UPDATE users SET created_at = now() - $2::interval, email = $3 WHERE id = $1`, id, pgSeconds(age), name+"@example.com")
		return id
	}
	connect := func(u uuid.UUID, rv string, lastData time.Duration, leased bool) uuid.UUID {
		t.Helper()
		v := uuid.New()
		exec(`INSERT INTO vehicles (id, user_id, rivian_vehicle_id) VALUES ($1,$2,$3)`, v, u, rv)
		exec(`INSERT INTO user_secrets (user_id, name, ciphertext, kek_id) VALUES ($1,'rivian.session','\x00','test') ON CONFLICT DO NOTHING`, u)
		if lastData > 0 {
			exec(`INSERT INTO vehicle_state (vehicle_id, at, user_id, source) VALUES ($1, now() - $2::interval, $3, 'test')`, v, pgSeconds(lastData), u)
		}
		if leased {
			exec(`INSERT INTO subscription_leases (vehicle_id, pod_id, expires_at) VALUES ($1,'pod-a', now() + interval '1 minute')`, rv)
		}
		return v
	}
	// Oldest first here; the list shows newest first.
	admin := mk("pg-admin", 400*24*time.Hour)
	exec(`UPDATE users SET role = 'admin' WHERE id = $1`, admin)
	purgeable := mk("pg-purgeable", 100*24*time.Hour) // never connected, past day 90
	quiet := mk("pg-quiet", 50*24*time.Hour)
	quietV := connect(quiet, "rv-quiet", 3*time.Hour, true) // leased, nothing for 3 h
	fresh := mk("pg-fresh", 40*24*time.Hour)
	freshV := connect(fresh, "rv-fresh", 10*time.Minute, true)
	reauth := mk("pg-reauth", 30*24*time.Hour)
	reauthV := connect(reauth, "rv-reauth", 5*time.Hour, true) // quiet too, but reauth is what it needs
	// Doing now (db/admin_live.go): fresh is driving (an open live drive written a minute ago), reauth is charging
	// (an open live charge written a minute ago). quiet has an open charge and an open drive last written 3 h ago:
	// a stalled feed, so neither counts.
	exec(`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, source, metadata)
	      VALUES ($1, $2, 'live-fresh', now() - interval '20 minutes', now() - interval '1 minute', 'live', '{"open": true}'),
	             ($3, $4, 'live-quiet', now() - interval '4 hours', now() - interval '3 hours', 'live', '{"open": true}')`, fresh, freshV, quiet, quietV)
	exec(`INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, source, final_state)
	      VALUES ($1, $2, 'live-reauth', now() - interval '1 hour', now() - interval '1 minute', 'live', 'charging_active'),
	             ($3, $4, 'live-quiet-c', now() - interval '5 hours', now() - interval '3 hours', 'live', 'charging_active')`, reauth, reauthV, quiet, quietV)
	exec(`UPDATE users SET needs_reauth = TRUE, needs_reauth_at = now() WHERE id = $1`, reauth)
	disabled := mk("pg-disabled", 20*24*time.Hour)
	exec(`UPDATE users SET disabled = TRUE WHERE id = $1`, disabled)
	newbie := mk("pg_new%", 24*time.Hour) // LIKE wildcards in the name

	ids := func(p db.AdminUsersPage) []uuid.UUID {
		out := make([]uuid.UUID, len(p.Users))
		for i, u := range p.Users {
			out[i] = u.ID
		}
		return out
	}
	list := func(q db.AdminUsersQuery) db.AdminUsersPage {
		t.Helper()
		p, err := db.ListUsersPageForAdmin(ctx, pool, q)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	same := func(what string, got []uuid.UUID, want ...uuid.UUID) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %v want %v", what, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%s: got %v want %v", what, got, want)
			}
		}
	}

	all := list(db.AdminUsersQuery{Limit: 50})
	same("all, newest first", ids(all), newbie, disabled, reauth, fresh, quiet, purgeable, admin)
	same("reauth", ids(list(db.AdminUsersQuery{Filter: db.AdminUsersReauth})), reauth)
	same("no data", ids(list(db.AdminUsersQuery{Filter: db.AdminUsersNoData})), quiet)
	same("admins", ids(list(db.AdminUsersQuery{Filter: db.AdminUsersAdmins})), admin)
	same("disabled", ids(list(db.AdminUsersQuery{Filter: db.AdminUsersDisabled})), disabled)
	same("live", ids(list(db.AdminUsersQuery{Filter: db.AdminUsersLive})), reauth, fresh)
	if db.ParseAdminUserFilter("live") != db.AdminUsersLive {
		t.Fatal("live filter not parsed")
	}
	for _, u := range all.Users {
		if u.Driving != (u.ID == fresh) || u.Charging != (u.ID == reauth) {
			t.Fatalf("doing now %s: driving %v charging %v", u.Username, u.Driving, u.Charging)
		}
	}
	for who, want := range map[uuid.UUID][2]bool{fresh: {true, false}, reauth: {false, true}, quiet: {false, false}} {
		det, err := db.GetUserDetailForAdmin(ctx, pool, who)
		if err != nil || det == nil || len(det.Vehicles) != 1 {
			t.Fatalf("detail %v %+v", err, det)
		}
		if v := det.Vehicles[0]; v.Driving != want[0] || v.Charging != want[1] {
			t.Fatalf("detail vehicle %s: driving %v charging %v, want %v", det.Username, v.Driving, v.Charging, want)
		}
	}
	same("attention", ids(list(db.AdminUsersQuery{Filter: db.AdminUsersAttention})), reauth, quiet, purgeable)
	same("search", ids(list(db.AdminUsersQuery{Q: "PG-QU"})), quiet)
	same("search is literal", ids(list(db.AdminUsersQuery{Q: "_new%"})), newbie)
	same("search no wildcard match", ids(list(db.AdminUsersQuery{Q: "g%n"})))
	same("search and filter", ids(list(db.AdminUsersQuery{Q: "quiet", Filter: db.AdminUsersReauth})))

	// Paging by two: every user once, in order, and the last page says so.
	var paged []uuid.UUID
	cursor := ""
	for i := 0; ; i++ {
		p := list(db.AdminUsersQuery{Limit: 2, Cursor: cursor})
		paged = append(paged, ids(p)...)
		if p.NextCursor == "" {
			break
		}
		cursor = p.NextCursor
		if i > 10 {
			t.Fatal("paging does not end")
		}
	}
	same("paged", paged, ids(all)...)
	if _, err := db.ListUsersPageForAdmin(ctx, pool, db.AdminUsersQuery{Cursor: "junk"}); !errors.Is(err, db.ErrBadCursor) {
		t.Fatalf("bad cursor: %v", err)
	}

	c, err := db.CountUsersForAdmin(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if c != (db.AdminUserCounts{All: 7, Attention: 3, Reauth: 1, NoData: 1, Admins: 1, Disabled: 1, Live: 2, ActiveAdmins: 1}) {
		t.Fatalf("counts %+v", c)
	}
	byID, err := db.AdminUsersByID(ctx, pool, []uuid.UUID{quiet, uuid.New(), admin})
	if err != nil || len(byID) != 2 {
		t.Fatalf("by id: %v %d", err, len(byID))
	}
	for _, u := range byID {
		if u.ID == quiet && (!u.Leased || !u.RivianConnected || u.VehicleCount != 1 || u.LastDataAt == nil) {
			t.Fatalf("quiet row %+v", u)
		}
	}

	// At scale: 100k users signed up over about two years, 10k with a
	// connected vehicle (a state row each), 2k of them leased, every 50th of
	// those quiet. The other 90k never connected, so most are past day 90:
	// a worst case for "needs attention" (the purge job keeps it small in
	// practice). Bounds are loose (shared CI runners); the plans are what
	// keeps them low.
	const N, connected, leased = 100_000, 10_000, 2_000
	start := time.Now()
	exec(`INSERT INTO users (id, username, email, display_name, created_at)
	      SELECT gen_random_uuid(), 'load-' || g, 'load-' || g || '@example.com', 'Load ' || g,
	             now() - (g * 10 || ' minutes')::interval
	        FROM generate_series(1, $1::int) g`, N)
	exec(`INSERT INTO vehicles (user_id, rivian_vehicle_id)
	      SELECT id, 'rv-load-' || substr(username, 6) FROM users
	       WHERE username LIKE 'load-%' AND substr(username, 6)::int <= $1`, connected)
	exec(`INSERT INTO user_secrets (user_id, name, ciphertext, kek_id)
	      SELECT user_id, 'rivian.session', '\x00', 'test' FROM vehicles WHERE rivian_vehicle_id LIKE 'rv-load-%'`)
	exec(`INSERT INTO vehicle_state (vehicle_id, at, user_id, source)
	      SELECT v.id, now() - CASE WHEN substr(v.rivian_vehicle_id, 9)::int % 50 = 0 THEN interval '5 hours' ELSE interval '5 minutes' END,
	             v.user_id, 'test'
	        FROM vehicles v WHERE v.rivian_vehicle_id LIKE 'rv-load-%'`)
	exec(`INSERT INTO subscription_leases (vehicle_id, pod_id, expires_at)
	      SELECT rivian_vehicle_id, 'pod-load', now() + interval '1 minute' FROM vehicles
	       WHERE rivian_vehicle_id LIKE 'rv-load-%' AND substr(rivian_vehicle_id, 9)::int <= $1`, leased)
	// 20 closed drives per connected vehicle over the last year, and 300 driving now (every 7th connected vehicle, up to
	// 300) plus 300 charging now: the live sets must come from an index range, not a scan of 200k drives.
	exec(`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, source)
	      SELECT v.user_id, v.id, v.rivian_vehicle_id || '-' || k, now() - (k * 17 || ' days')::interval - interval '1 hour',
	             now() - (k * 17 || ' days')::interval, 'live'
	        FROM vehicles v CROSS JOIN generate_series(1, 20) k WHERE v.rivian_vehicle_id LIKE 'rv-load-%'`)
	exec(`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, source, metadata)
	      SELECT v.user_id, v.id, v.rivian_vehicle_id || '-now', now() - interval '10 minutes', now() - interval '30 seconds', 'live', '{"open": true}'
	        FROM vehicles v WHERE v.rivian_vehicle_id LIKE 'rv-load-%' AND substr(v.rivian_vehicle_id, 9)::int % 7 = 0
	         AND substr(v.rivian_vehicle_id, 9)::int <= 2100`)
	exec(`INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, source, final_state)
	      SELECT v.user_id, v.id, v.rivian_vehicle_id || '-c', now() - interval '1 hour', now() - interval '30 seconds', 'live', 'charging_active'
	        FROM vehicles v WHERE v.rivian_vehicle_id LIKE 'rv-load-%' AND substr(v.rivian_vehicle_id, 9)::int % 7 = 1
	         AND substr(v.rivian_vehicle_id, 9)::int <= 2100`)
	exec(`ANALYZE`)
	t.Logf("seeded %d users in %s", N, time.Since(start).Round(time.Millisecond))

	timed := func(what string, bound time.Duration, f func()) {
		t.Helper()
		s := time.Now()
		f()
		d := time.Since(s)
		t.Logf("%-26s %s", what, d.Round(time.Millisecond))
		if d > bound {
			t.Errorf("%s took %s, bound %s", what, d, bound)
		}
	}
	var first db.AdminUsersPage
	timed("first page (50)", 500*time.Millisecond, func() { first = list(db.AdminUsersQuery{Limit: 50}) })
	if len(first.Users) != 50 || first.NextCursor == "" {
		t.Fatalf("first page %d rows, cursor %q", len(first.Users), first.NextCursor)
	}
	timed("next page (50)", 500*time.Millisecond, func() { list(db.AdminUsersQuery{Limit: 50, Cursor: first.NextCursor}) })
	var quietPage db.AdminUsersPage
	timed("no data filter", time.Second, func() { quietPage = list(db.AdminUsersQuery{Limit: 50, Filter: db.AdminUsersNoData}) })
	if len(quietPage.Users) != 41 { // 40 seeded (every 50th of 2,000) plus pg-quiet
		t.Fatalf("no data: %d", len(quietPage.Users))
	}
	var livePage db.AdminUsersPage
	timed("live filter", time.Second, func() { livePage = list(db.AdminUsersQuery{Limit: 200, Filter: db.AdminUsersLive}) })
	if len(livePage.Users) != 200 || livePage.NextCursor == "" {
		t.Fatalf("live: %d rows, cursor %q", len(livePage.Users), livePage.NextCursor)
	}
	timed("attention filter", 2*time.Second, func() { list(db.AdminUsersQuery{Limit: 50, Filter: db.AdminUsersAttention}) })
	var hit db.AdminUsersPage
	timed("search", time.Second, func() { hit = list(db.AdminUsersQuery{Limit: 50, Q: "load-77777@"}) })
	if len(hit.Users) != 1 {
		t.Fatalf("search: %d", len(hit.Users))
	}
	var cs db.AdminUserCounts
	timed("counts", 3*time.Second, func() {
		if cs, err = db.CountUsersForAdmin(ctx, pool); err != nil {
			t.Fatal(err)
		}
	})
	if cs.All != N+7 || cs.NoData != 41 || cs.Live != 602 { // 300 driving + 300 charging + fresh + reauth
		t.Fatalf("counts at scale %+v", cs)
	}
	if cs.All != N+7 || cs.NoData != 41 {
		t.Fatalf("counts at scale %+v", cs)
	}
}

func pgSeconds(d time.Duration) string {
	return fmt.Sprintf("%d seconds", int(d.Seconds()))
}

// The user page's per-vehicle "asleep" reads the newest frame only while a pod streams that vehicle: of one account's
// sleeping trucks, only the one with a live lease is streaming (an expired lease does not count).
func TestAdminUserDetailStreamingPerVehicle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, startPostgres(ctx, t))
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
	exec(`SELECT rivolt_ensure_vehicle_state_partition(now())`)
	u, err := db.EnsureUser(ctx, pool, "two-trucks")
	if err != nil {
		t.Fatal(err)
	}
	for _, rv := range []string{"rv-leased", "rv-unleased", "rv-expired"} {
		exec(`INSERT INTO vehicles (user_id, rivian_vehicle_id) VALUES ($1, $2)`, u, rv)
		exec(`INSERT INTO vehicle_state (vehicle_id, at, user_id, source, power_state)
		      SELECT id, now() - interval '1 minute', $1, 'live', 'sleep' FROM vehicles WHERE rivian_vehicle_id = $2`, u, rv)
	}
	exec(`INSERT INTO subscription_leases (vehicle_id, pod_id, expires_at) VALUES
	        ('rv-leased', 'pod-a', now() + interval '1 minute'), ('rv-expired', 'pod-a', now() - interval '1 minute')`)
	det, err := db.GetUserDetailForAdmin(ctx, pool, u)
	if err != nil || det == nil || len(det.Vehicles) != 3 {
		t.Fatalf("detail %v %+v", err, det)
	}
	for _, v := range det.Vehicles {
		if v.PowerState != "sleep" || v.Streaming != (v.RivianVehicleID == "rv-leased") {
			t.Fatalf("vehicle %s: power %q streaming %v", v.RivianVehicleID, v.PowerState, v.Streaming)
		}
	}
}
