//go:build integration

package rivian

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/charges"
	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/drives"
	"github.com/apohor/rivolt/internal/samples"
)

// Dec 5: two Rivolt accounts held the same truck; the lease's subscription ran under one of them and the other account's vehicle
// row stopped recording. With shared feeds both accounts get the truck's states, its drive and its charge, each in its own rows,
// from the one subscription; an account that may not record (re-auth pending) gets nothing.
func TestSharedVehicleRecordsForEveryAccount(t *testing.T) {
	pool := ownerTestPool(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const rid = "01-shared-feed"
	sess := time.Now().Add(-time.Hour)
	older := time.Now().Add(-48 * time.Hour)
	a := addOwner(ctx, t, pool, "shared-a", rid, false, false, &sess)  // streams (fresher session)
	b := addOwner(ctx, t, pool, "shared-b", rid, false, false, &older) // follower
	c := addOwner(ctx, t, pool, "shared-c", rid, true, false, &older)  // re-auth pending: must not record

	resolvers := db.NewVehicleResolverFactory(pool)
	df, cf, sf := drives.NewFactory(pool, resolvers), charges.NewFactory(pool, resolvers), samples.NewFactory(pool, resolvers)
	accounts := NewLiveAccountRegistry(func(uuid.UUID) *LiveClient { return NewLive() })
	reg := NewMonitorRegistry(pool, accounts, df, cf, sf, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	reg.SetParent(ctx)
	reg.rehydrate = func(context.Context, uuid.UUID) bool { return true }

	if owner, err := reg.ownerOf(rid); err != nil || owner != a {
		t.Fatalf("ownerOf = %v, %v; want the fresher session's account", owner, err)
	}
	src := reg.Start(ctx, a)
	// The lease's subscription, as run() holds it (no Rivian connection in a test).
	run, stop := context.WithCancel(ctx)
	defer stop()
	src.mu.Lock()
	src.active[rid] = stop
	src.activeCtx[rid] = run
	src.mu.Unlock()
	// b's Rivian list has the truck (its monitor reads it once a day; set here instead of a Rivian call).
	fol := reg.Start(ctx, b)
	listed(fol, rid)

	states := reg.FeedShared(ctx)
	if !fol.Fed(rid) {
		t.Fatal("the second account does not record the shared truck")
	}
	if m := reg.For(c); m != nil && m.Subscribed(rid) {
		t.Fatal("an account with re-auth pending records the shared truck")
	}
	if states["fed"] != 1 || states["no_monitor"] != 0 {
		t.Errorf("states = %v, want one fed follower", states)
	}
	waitFor(t, "the follower to join the feed", func() bool { return src.feeds.followers(rid) == 1 })

	// A drive, a park, then a charge, as the streaming account's recorder sees them.
	t0 := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	var prev *State
	feed := func(st State) {
		st.VehicleID = rid
		cur := st
		src.mu.Lock()
		src.putCacheLocked(rid, &cur)
		src.mu.Unlock()
		src.record(ctx, rid, prev, &cur)
		prev = &cur
	}
	at := t0
	odo := 20000.0
	for i := 0; i < 5; i++ {
		feed(State{At: at, Gear: "P", PowerState: "ready", BatteryLevelPct: 80, OdometerKm: odo, Latitude: 30.1, Longitude: -97.1})
		at = at.Add(20 * time.Second)
	}
	for i := 0; i < 60; i++ { // 10 minutes at about 60 km/h
		odo += 0.17
		feed(State{At: at, Gear: "D", PowerState: "go", BatteryLevelPct: 80 - float64(i)*0.05, OdometerKm: odo, SpeedKph: 60,
			Latitude: 30.1 + float64(i)*0.001, Longitude: -97.1})
		at = at.Add(10 * time.Second)
	}
	for i := 0; i < 40; i++ {
		feed(State{At: at, Gear: "P", PowerState: "ready", BatteryLevelPct: 77, OdometerKm: odo, Latitude: 30.16, Longitude: -97.1})
		at = at.Add(30 * time.Second)
	}
	soc := 60.0
	for i := 0; i < 80; i++ { // 40 minutes at 7 kW
		soc += 0.15
		feed(State{At: at, Gear: "P", PowerState: "ready", BatteryLevelPct: soc, OdometerKm: odo, ChargerState: "charging_active",
			ChargerPowerKW: 7, Latitude: 30.16, Longitude: -97.1})
		at = at.Add(30 * time.Second)
	}
	for i := 0; i < 10; i++ {
		feed(State{At: at, Gear: "P", PowerState: "ready", BatteryLevelPct: soc, OdometerKm: odo, ChargerState: "charging_complete",
			Latitude: 30.16, Longitude: -97.1})
		at = at.Add(30 * time.Second)
	}

	rows := func(uid uuid.UUID) (states, drives, charges int) {
		t.Helper()
		if err := pool.QueryRowContext(ctx, `
			SELECT (SELECT count(*) FROM vehicle_state WHERE user_id = $1),
			       (SELECT count(*) FROM drives WHERE user_id = $1 AND source = 'live' AND distance_mi > 0),
			       (SELECT count(*) FROM charges WHERE user_id = $1 AND source = 'live')`, uid).Scan(&states, &drives, &charges); err != nil {
			t.Fatal(err)
		}
		return
	}
	wantS, wantD, wantC := rows(a)
	if wantS == 0 || wantD == 0 || wantC == 0 {
		t.Fatalf("the streaming account recorded states=%d drives=%d charges=%d; the frames do not make a drive and a charge", wantS, wantD, wantC)
	}
	waitFor(t, "the follower's rows", func() bool {
		s, d, c := rows(b)
		return s == wantS && d == wantD && c == wantC
	})
	// Each account's rows are on its own vehicle row.
	var shared int
	if err := pool.QueryRowContext(ctx, `
		SELECT count(*) FROM vehicle_state vs JOIN vehicles v ON v.id = vs.vehicle_id
		 WHERE vs.user_id <> v.user_id AND v.rivian_vehicle_id = $1`, rid).Scan(&shared); err != nil {
		t.Fatal(err)
	}
	if shared != 0 {
		t.Errorf("%d rows written under one account onto another account's vehicle row", shared)
	}
	if s, d, ch := rows(c); s+d+ch != 0 {
		t.Errorf("the re-auth-pending account got rows: states=%d drives=%d charges=%d", s, d, ch)
	}

	// The account loses the right to record (re-auth pending now): the next pass ends its fed run.
	if _, err := pool.ExecContext(ctx, `UPDATE users SET needs_reauth = TRUE WHERE id = $1`, b); err != nil {
		t.Fatal(err)
	}
	reg.FeedShared(ctx)
	waitFor(t, "the fed run to end", func() bool { return !fol.Subscribed(rid) })

	// The streaming account's session lapses while the follower's is fine. Its run would wait for re-auth and send nothing, and
	// the heal counts it as streaming: the pass moves the subscription to the account ownerOf picks, the healthy one.
	if _, err := pool.ExecContext(ctx, `UPDATE users SET needs_reauth = (id = $1) WHERE id IN ($1, $2)`, a, b); err != nil {
		t.Fatal(err)
	}
	if st := reg.FeedShared(ctx); st["handoff"] != 1 {
		t.Errorf("states = %v, want one account in handoff", st)
	}
	if src.Subscribed(rid) {
		t.Error("the re-auth-pending account still holds the subscription")
	}
	if !fol.Subscribed(rid) || fol.Fed(rid) {
		t.Errorf("the healthy account: subscribed=%v fed=%v, want its own subscription", fol.Subscribed(rid), fol.Fed(rid))
	}
	fol.Unsubscribe(rid)
}
