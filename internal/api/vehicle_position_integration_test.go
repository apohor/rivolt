//go:build integration

package api

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/db"
)

// currentPosition from recorded state: the newest reading with a position, only
// when it is recent, scoped to the user.
func TestCurrentPosition_PG(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`SELECT rivolt_ensure_vehicle_state_partition(now())`)
	alice, _ := db.EnsureUser(ctx, pool, "pos-alice")
	bob, _ := db.EnsureUser(ctx, pool, "pos-bob")
	veh := uuid.New()
	exec(`INSERT INTO vehicles (id, user_id, rivian_vehicle_id) VALUES ($1, $2, 'rv-pos')`, veh, alice)
	now := time.Now().UTC()
	row := func(ago time.Duration, lat, lon, soc any) {
		exec(`INSERT INTO vehicle_state (vehicle_id, at, user_id, source, lat, lon, battery_level_pct) VALUES ($1, $2, $3, 't', $4, $5, $6)`,
			veh, now.Add(-ago), alice, lat, lon, soc)
	}
	// Newest row has no position: the newest WITH one is used.
	row(2*time.Hour, 35.37, -119.02, 61.5)
	row(10*time.Minute, nil, nil, 60.0)
	row(3*time.Hour, 36.0, -120.0, 70.0)
	got, ok := currentPosition(ctx, nil, pool, alice, "rv-pos", now)
	if !ok || got.Lat != 35.37 || got.Lon != -119.02 || got.SoC != 61.5 || got.VehicleID != "rv-pos" {
		t.Fatalf("position = %+v ok=%v, want the 2 h old row with a position", got, ok)
	}
	// Another user's id for the same vehicle id finds nothing.
	if _, ok := currentPosition(ctx, nil, pool, bob, "rv-pos", now); ok {
		t.Error("bob must not read alice's truck")
	}
	// 13 h later the same reading is old: with no drive since it, it is where the truck was parked (last known).
	if got, ok := currentPosition(ctx, nil, pool, alice, "rv-pos", now.Add(13*time.Hour)); !ok || !got.LastKnown || got.Lat != 35.37 {
		t.Errorf("13 h later, parked since: %+v ok=%v, want the same spot marked last known", got, ok)
	}
	// A drive after the fix: the truck has left that spot.
	exec(`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, source) VALUES ($1, $2, 'pos-d1', $3, $4, 't')`,
		alice, veh, now.Add(-time.Hour), now.Add(-30*time.Minute))
	if _, ok := currentPosition(ctx, nil, pool, alice, "rv-pos", now.Add(13*time.Hour)); ok {
		t.Error("an old reading with a drive after it must not be used")
	}
	// The same drive does not matter while the reading is recent.
	if _, ok := currentPosition(ctx, nil, pool, alice, "rv-pos", now); !ok {
		t.Error("a recent reading is used whatever the drives")
	}
	// A zero charge (a broken reading) is not a position to plan from.
	exec(`UPDATE vehicle_state SET battery_level_pct = 0 WHERE vehicle_id = $1 AND lat = 35.37`, veh)
	if _, ok := currentPosition(ctx, nil, pool, alice, "rv-pos", now); ok {
		t.Error("a 0 % reading must not be used")
	}
}

// The fix time is location_fix_at, not the row time: a parked truck keeps writing rows that carry an old fix. Drives after it decide.
func TestCurrentPositionFromStoredRows(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if _, err := pool.ExecContext(ctx, `SELECT rivolt_ensure_vehicle_state_partition(now())`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	truck := func(name string) (uuid.UUID, string, string) {
		t.Helper()
		uid, err := db.EnsureUser(ctx, pool, "pos-"+name)
		if err != nil {
			t.Fatal(err)
		}
		rv := "rv-pos-" + name
		var vid string
		if err := pool.QueryRow(`INSERT INTO vehicles (user_id, rivian_vehicle_id, pack_kwh) VALUES ($1,$2,135) RETURNING id`, uid, rv).Scan(&vid); err != nil {
			t.Fatal(err)
		}
		return uid, rv, vid
	}
	// row: a stored reading at `at`, with the fix it carried (nil: no fix time) and a position or none.
	row := func(uid uuid.UUID, vid string, at time.Time, fix *time.Time, lat, lon any) {
		t.Helper()
		if _, err := pool.Exec(`INSERT INTO vehicle_state (user_id, vehicle_id, at, source, battery_level_pct, lat, lon, location_fix_at)
			VALUES ($1,$2,$3,'live',66,$4,$5,$6)`, uid, vid, at, lat, lon, fix); err != nil {
			t.Fatalf("seed state: %v", err)
		}
	}
	drive := func(uid uuid.UUID, vid string, start, end time.Time) {
		t.Helper()
		if _, err := pool.Exec(`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, source)
			VALUES ($1,$2,$3,$4,$5,'live')`, uid, vid, uuid.NewString(), start, end); err != nil {
			t.Fatalf("seed drive: %v", err)
		}
	}
	at := func(d time.Duration) *time.Time { x := now.Add(-d); return &x }

	// Fresh: a fix an hour old is where the truck is.
	uid, rv, vid := truck("fresh")
	row(uid, vid, now.Add(-time.Minute), at(time.Hour), 35.1, -119.1)
	if p, ok := currentPosition(ctx, nil, pool, uid, rv, now); !ok || p.LastKnown || p.Lat != 35.1 || !p.At.Equal(*at(time.Hour)) {
		t.Errorf("fresh: %+v %v", p, ok)
	}

	// Parked: the newest row is a minute old but its fix is three days old, and the last drive ended at the fix. It starts there, last known.
	uid, rv, vid = truck("parked")
	drive(uid, vid, now.Add(-74*time.Hour), now.Add(-72*time.Hour).Add(2*time.Minute))
	row(uid, vid, now.Add(-time.Minute), at(72*time.Hour), 35.2, -119.2)
	if p, ok := currentPosition(ctx, nil, pool, uid, rv, now); !ok || !p.LastKnown || p.Lat != 35.2 || !p.At.Equal(*at(72 * time.Hour)) {
		t.Errorf("parked: %+v %v", p, ok)
	}

	// Drove since: the same old fix, then a drive yesterday. No start.
	uid, rv, vid = truck("drove")
	row(uid, vid, now.Add(-time.Minute), at(72*time.Hour), 35.3, -119.3)
	drive(uid, vid, now.Add(-24*time.Hour), now.Add(-23*time.Hour))
	if p, ok := currentPosition(ctx, nil, pool, uid, rv, now); ok {
		t.Errorf("drove since the fix: %+v", p)
	}
	// The same user's second truck: the first truck's drive since does not move it. It still starts where it was parked.
	var vid2 string
	if err := pool.QueryRow(`INSERT INTO vehicles (user_id, rivian_vehicle_id, pack_kwh) VALUES ($1,'rv-pos-drove-2',135) RETURNING id`, uid).Scan(&vid2); err != nil {
		t.Fatal(err)
	}
	row(uid, vid2, now.Add(-time.Minute), at(72*time.Hour), 35.4, -119.4)
	if p, ok := currentPosition(ctx, nil, pool, uid, "rv-pos-drove-2", now); !ok || !p.LastKnown || p.Lat != 35.4 {
		t.Errorf("second truck, parked since: %+v %v (the other truck's drive must not count)", p, ok)
	}
	// A truck of another user is not found at all.
	if _, ok := currentPosition(ctx, nil, pool, uid, "rv-pos-parked", now); ok {
		t.Error("a truck of another user must not be found")
	}

	// A newer row that says 0,0 (a frame with no position) does not hide the real fix before it.
	uid, rv, vid = truck("zero")
	row(uid, vid, now.Add(-2*time.Hour), at(2*time.Hour), 35.5, -119.5)
	row(uid, vid, now.Add(-time.Minute), nil, 0.0, 0.0)
	if p, ok := currentPosition(ctx, nil, pool, uid, rv, now); !ok || p.Lat != 35.5 || p.LastKnown {
		t.Errorf("0,0 newest row: %+v %v, want the real fix before it", p, ok)
	}

	// No fix: rows with no position at all.
	uid, rv, vid = truck("nofix")
	row(uid, vid, now.Add(-time.Minute), nil, nil, nil)
	if p, ok := currentPosition(ctx, nil, pool, uid, rv, now); ok {
		t.Errorf("no fix: %+v", p)
	}
}
