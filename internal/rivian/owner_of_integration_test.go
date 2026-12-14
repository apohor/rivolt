//go:build integration

// Postgres-backed test for MonitorRegistry.ownerOf. Pins the tie-break
// that decides which account's session drives a vehicle's subscription
// when more than one Rivolt account owns the same physical Rivian car
// (the duplicate-account case). The naive LIMIT 1 bound the
// subscription to an arbitrary row, which parked telemetry under a
// still-needs_reauth account even though a re-authed account existed.
//
// Run with: go test -tags=integration ./internal/rivian/...
package rivian

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/charges"
	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/drives"
	"github.com/apohor/rivolt/internal/entitlements"
	"github.com/apohor/rivolt/internal/recordgate"
	"github.com/apohor/rivolt/internal/samples"
	"github.com/apohor/rivolt/internal/testpg"
)

func ownerTestPool(t *testing.T) *sql.DB {
	t.Helper()
	if os.Getenv("RIVOLT_SKIP_INTEGRATION") != "" {
		t.Skip("RIVOLT_SKIP_INTEGRATION set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	dsn := testpg.DSN(ctx, t)
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

// addOwner inserts a user (with role, needs_reauth, disabled) plus a
// vehicles row for rivianID, and optionally a rivian.session secret
// with the given age. Returns the user id.
func addOwner(ctx context.Context, t *testing.T, pool *sql.DB, name, rivianID string, needsReauth, disabled bool, session *time.Time) uuid.UUID {
	t.Helper()
	var uid uuid.UUID
	if err := pool.QueryRowContext(ctx, `
		INSERT INTO users (id, username, email, needs_reauth, disabled)
		VALUES (gen_random_uuid(), $1, $1 || '@example.test', $2, $3) RETURNING id`,
		name, needsReauth, disabled,
	).Scan(&uid); err != nil {
		t.Fatalf("insert user %s: %v", name, err)
	}
	if session != nil {
		if _, err := pool.ExecContext(ctx, `
			INSERT INTO user_secrets (user_id, name, ciphertext, kek_id, updated_at)
			VALUES ($1, 'rivian.session', '\x00', 'test', $2)`, uid, *session); err != nil {
			t.Fatalf("insert session %s: %v", name, err)
		}
	}
	if _, err := pool.ExecContext(ctx,
		`INSERT INTO vehicles (user_id, rivian_vehicle_id) VALUES ($1, $2)`, uid, rivianID); err != nil {
		t.Fatalf("insert vehicle %s: %v", name, err)
	}
	return uid
}

func newOwnerRegistry(pool *sql.DB) *MonitorRegistry {
	return NewMonitorRegistry(pool, nil, nil, nil, nil, nil, slog.New(slog.NewTextHandler(os.Stderr, nil)))
}

// TestOwnerOf_PrefersHealthyOwner is bruce's exact case: two accounts
// own one car; the healthy (re-authed, fresh session) one must win over
// the needs_reauth one regardless of insertion order.
func TestOwnerOf_PrefersHealthyOwner(t *testing.T) {
	pool := ownerTestPool(t)
	ctx := context.Background()
	const vin = "01-shared"

	old := time.Now().Add(-720 * time.Hour) // stale June-era session
	fresh := time.Now().Add(-1 * time.Hour) // re-authed recently
	// Insert the STUCK account first so a naive LIMIT 1 would pick it.
	stuck := addOwner(ctx, t, pool, "stuck", vin, true /*needs_reauth*/, false, &old)
	healthy := addOwner(ctx, t, pool, "healthy", vin, false, false, &fresh)

	got, err := newOwnerRegistry(pool).ownerOf(vin)
	if err != nil {
		t.Fatalf("ownerOf: %v", err)
	}
	if got != healthy {
		t.Fatalf("ownerOf = %s, want healthy owner %s (not stuck %s)", got, healthy, stuck)
	}
}

// TestOwnerOf_SingleOwnerUnaffected: the common case still returns the
// sole owner even with no stored session.
func TestOwnerOf_SingleOwnerUnaffected(t *testing.T) {
	pool := ownerTestPool(t)
	ctx := context.Background()
	const vin = "01-solo"
	only := addOwner(ctx, t, pool, "solo", vin, false, false, nil)

	got, err := newOwnerRegistry(pool).ownerOf(vin)
	if err != nil {
		t.Fatalf("ownerOf: %v", err)
	}
	if got != only {
		t.Fatalf("ownerOf = %s, want sole owner %s", got, only)
	}
}

// TestOwnerOf_DisabledDeprioritized: an enabled owner wins over a
// disabled one even if the disabled one has the fresher session.
func TestOwnerOf_DisabledDeprioritized(t *testing.T) {
	pool := ownerTestPool(t)
	ctx := context.Background()
	const vin = "01-disabled-case"

	fresh := time.Now().Add(-1 * time.Hour)
	older := time.Now().Add(-10 * time.Hour)
	disabled := addOwner(ctx, t, pool, "disabled", vin, false, true, &fresh)
	enabled := addOwner(ctx, t, pool, "enabled", vin, false, false, &older)

	got, err := newOwnerRegistry(pool).ownerOf(vin)
	if err != nil {
		t.Fatalf("ownerOf: %v", err)
	}
	if got != enabled {
		t.Fatalf("ownerOf = %s, want enabled owner %s (not disabled %s)", got, enabled, disabled)
	}
}

// TestOwnerOf_NoRowsIsErrNoRows: an unknown vehicle surfaces
// sql.ErrNoRows so EnsureSubscribed can no-op cleanly.
func TestOwnerOf_NoRowsIsErrNoRows(t *testing.T) {
	pool := ownerTestPool(t)
	if _, err := newOwnerRegistry(pool).ownerOf("01-nonexistent"); err != sql.ErrNoRows {
		t.Fatalf("ownerOf(unknown) err = %v, want sql.ErrNoRows", err)
	}
}

// With the Pro-only model on, an owner allowed to record wins over a paused one even when the paused owner has the fresher session, so a paused
// member never owns the stream on their own session; with no gate the fresher session wins as before.
func TestOwnerOf_PrefersAllowedOverPaused(t *testing.T) {
	pool := ownerTestPool(t)
	ctx := context.Background()
	const vin = "01-paused-pref"
	fresh := time.Now().Add(-1 * time.Hour)
	older := time.Now().Add(-10 * time.Hour)
	paused := addOwner(ctx, t, pool, "po-paused", vin, false, false, &fresh)
	allowed := addOwner(ctx, t, pool, "po-allowed", vin, false, false, &older)
	// The paused account was created 50 days ago, its trial and grace over; the other is new.
	if _, err := pool.ExecContext(ctx, `UPDATE users SET created_at = now() - interval '50 days' WHERE id = $1`, paused); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `UPDATE vehicles SET created_at = now() - interval '50 days' WHERE user_id = $1`, paused); err != nil {
		t.Fatal(err)
	}

	recordgate.Set("")
	if got, err := newOwnerRegistry(pool).ownerOf(vin); err != nil || got != paused {
		t.Fatalf("no gate: owner %s %v, want the fresher session %s", got, err, paused)
	}
	p := entitlements.Policy{From: time.Now().Add(-100 * 24 * time.Hour), Trial: 30 * 24 * time.Hour, Grace: 7 * 24 * time.Hour}
	recordgate.Set(entitlements.RecordingAllowedSQL(p, "now()", uuid.Nil, recordgate.Alias))
	t.Cleanup(func() { recordgate.Set("") })
	if got, err := newOwnerRegistry(pool).ownerOf(vin); err != nil || got != allowed {
		t.Fatalf("gate on: owner %s %v, want the allowed account %s", got, err, allowed)
	}
}

// A paused account is not a shared-truck holder: it is not recorded as a follower, and a stream on its session is handed to a member who is
// allowed. With no gate both are holders, as before.
func TestSharedHolders_ExcludePausedAccounts(t *testing.T) {
	pool := ownerTestPool(t)
	ctx := context.Background()
	const vin = "01-holders-paused"
	fresh := time.Now().Add(-1 * time.Hour)
	paused := addOwner(ctx, t, pool, "sh-paused", vin, false, false, &fresh)
	allowed := addOwner(ctx, t, pool, "sh-allowed", vin, false, false, &fresh)
	if _, err := pool.ExecContext(ctx, `UPDATE users SET created_at = now() - interval '50 days' WHERE id = $1`, paused); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `UPDATE vehicles SET created_at = now() - interval '50 days' WHERE user_id = $1`, paused); err != nil {
		t.Fatal(err)
	}
	holders := func() map[uuid.UUID]bool {
		hs, err := newOwnerRegistry(pool).sharedHolders(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := map[uuid.UUID]bool{}
		for _, h := range hs {
			if h.vehicle == vin {
				out[h.user] = true
			}
		}
		return out
	}
	recordgate.Set("")
	if h := holders(); !h[paused] || !h[allowed] {
		t.Fatalf("no gate: holders %v, want both", h)
	}
	p := entitlements.Policy{From: time.Now().Add(-100 * 24 * time.Hour), Trial: 30 * 24 * time.Hour, Grace: 7 * 24 * time.Hour}
	recordgate.Set(entitlements.RecordingAllowedSQL(p, "now()", uuid.Nil, recordgate.Alias))
	t.Cleanup(func() { recordgate.Set("") })
	if h := holders(); h[paused] || !h[allowed] {
		t.Fatalf("gate on: holders %v, want only the allowed account", h)
	}
}

// Pro-only pause on a shared truck: the stream runs on a paused account's session. With an allowed co-owner the pass hands the subscription
// to it; when the co-owner cannot record (re-auth pending) the pass ends the stream, so the paused session is not used either way.
func TestSharedFeed_PausedSourceIsHandedOffOrStopped(t *testing.T) {
	pool := ownerTestPool(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const rid = "01-paused-source"
	sess := time.Now().Add(-time.Hour)
	a := addOwner(ctx, t, pool, "ps-a", rid, false, false, &sess) // streams, will be paused
	b := addOwner(ctx, t, pool, "ps-b", rid, false, false, &sess) // allowed co-owner
	for _, q := range []string{
		`UPDATE users SET created_at = now() - interval '60 days' WHERE id = $1`,
		`UPDATE vehicles SET created_at = now() - interval '60 days' WHERE user_id = $1`} {
		if _, err := pool.ExecContext(ctx, q, a); err != nil {
			t.Fatal(err)
		}
	}
	// b is a subscriber: allowed.
	if _, err := pool.ExecContext(ctx, `INSERT INTO entitlements (user_id, source, status, current_period_end, external_id) VALUES ($1, 'stripe', 'active', now() + interval '30 days', 'ps-sub')`, b); err != nil {
		t.Fatal(err)
	}
	p := entitlements.Policy{From: time.Now().Add(-100 * 24 * time.Hour), Trial: 30 * 24 * time.Hour, Grace: 7 * 24 * time.Hour}
	recordgate.Set(entitlements.RecordingAllowedSQL(p, "now()", uuid.Nil, recordgate.Alias))
	t.Cleanup(func() { recordgate.Set("") })

	resolvers := db.NewVehicleResolverFactory(pool)
	df, cf, sf := drives.NewFactory(pool, resolvers), charges.NewFactory(pool, resolvers), samples.NewFactory(pool, resolvers)
	accounts := NewLiveAccountRegistry(func(uuid.UUID) *LiveClient { return NewLive() })
	reg := NewMonitorRegistry(pool, accounts, df, cf, sf, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	reg.SetParent(ctx)
	reg.rehydrate = func(context.Context, uuid.UUID) bool { return true }

	src := reg.Start(ctx, a)
	run, stop := context.WithCancel(ctx)
	defer stop()
	src.mu.Lock()
	src.active[rid] = stop
	src.activeCtx[rid] = run
	src.mu.Unlock()
	fol := reg.Start(ctx, b)
	listed(fol, rid)

	reg.FeedShared(ctx)
	if src.Subscribed(rid) {
		t.Fatal("the paused account still holds the subscription")
	}
	if !fol.Subscribed(rid) || fol.Fed(rid) {
		t.Fatalf("the allowed co-owner: subscribed=%v fed=%v, want its own subscription", fol.Subscribed(rid), fol.Fed(rid))
	}
	fol.Unsubscribe(rid)

	// The co-owner needs re-auth: nobody allowed can record, and the paused session must not keep streaming.
	run2, stop2 := context.WithCancel(ctx)
	defer stop2()
	src.mu.Lock()
	src.active[rid] = stop2
	src.activeCtx[rid] = run2
	src.mu.Unlock()
	if _, err := pool.ExecContext(ctx, `UPDATE users SET needs_reauth = TRUE WHERE id = $1`, b); err != nil {
		t.Fatal(err)
	}
	reg.FeedShared(ctx)
	if src.Subscribed(rid) {
		t.Fatal("a paused account's session keeps streaming when no allowed co-owner can take the truck")
	}
}

// The condition's readers: Allowed, Paused (one read for many accounts) and Cached (a failed read is allowed once and not remembered).
func TestRecordGate_AllowedPausedCached(t *testing.T) {
	pool := ownerTestPool(t)
	ctx := context.Background()
	const rid = "01-rg-readers"
	fresh := time.Now().Add(-time.Hour)
	paused := addOwner(ctx, t, pool, "rr-paused", rid+"a", false, false, &fresh)
	okUser := addOwner(ctx, t, pool, "rr-ok", rid+"b", false, false, &fresh) // a new account: in its trial window
	if _, err := pool.ExecContext(ctx, `UPDATE users SET created_at = now() - interval '60 days' WHERE id = $1`, paused); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `UPDATE vehicles SET created_at = now() - interval '60 days' WHERE user_id = $1`, paused); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { recordgate.Set("") })
	recordgate.Set("")
	if !recordgate.Allowed(ctx, pool, paused) {
		t.Fatal("no gate: allowed")
	}
	p := entitlements.Policy{From: time.Now().Add(-100 * 24 * time.Hour), Trial: 30 * 24 * time.Hour, Grace: 7 * 24 * time.Hour}
	recordgate.Set(entitlements.RecordingAllowedSQL(p, "now()", uuid.Nil, recordgate.Alias))
	if recordgate.Allowed(ctx, pool, paused) {
		t.Fatal("a 60-day-old account past its trial and grace is allowed")
	}
	if !recordgate.Allowed(ctx, pool, uuid.New()) {
		t.Fatal("a missing user row must be allowed")
	}
	got, err := recordgate.Paused(ctx, pool, []uuid.UUID{paused, okUser, uuid.New()})
	if err != nil || len(got) != 1 || got[0] != paused {
		t.Fatalf("Paused = %v, %v; want only the paused account", got, err)
	}

	// A failed read is allowed and not remembered; the next call asks again.
	closed := ownerTestPool(t)
	_ = closed.Close()
	cached := recordgate.Cached(closed, paused, time.Minute)
	if !cached(ctx) {
		t.Fatal("a failed read must allow")
	}
	live := recordgate.Cached(pool, paused, time.Minute)
	if live(ctx) {
		t.Fatal("cached read of a paused account allowed")
	}
	if live(ctx) {
		t.Fatal("remembered answer changed")
	}
}
