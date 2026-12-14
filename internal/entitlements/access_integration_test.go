//go:build integration

package entitlements

import (
	"context"
	"testing"
	"time"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/testpg"
)

// The Pro-only model over real rows: the trial starts at the first real truck, grace keeps Pro, and a paused account is free.
func TestProOnlyModelAgainstPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pool, err := db.Open(ctx, testpg.DSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	uid, err := db.EnsureUser(ctx, pool, "proonly-a")
	if err != nil {
		t.Fatal(err)
	}
	var created time.Time
	if err := pool.QueryRowContext(ctx, `SELECT created_at FROM users WHERE id = $1`, uid).Scan(&created); err != nil {
		t.Fatal(err)
	}
	// The switch is before the account's creation, so it is a new account.
	p := Policy{From: created.Add(-time.Hour), Trial: 30 * dayD, Grace: 7 * dayD}
	s := New(pool, Config{Billing: true, Policy: p})
	now := created.Add(time.Minute)
	s.now = func() time.Time { return now }

	st, err := s.State(ctx, uid)
	if err != nil || !st.Pro || st.Phase != PhaseTrial || st.TrialEnds != nil {
		t.Fatalf("no truck: %+v %v, want a trial that has not started", st, err)
	}
	// An import row is not a truck.
	if _, err := pool.ExecContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model) VALUES ($1, 'electrafi-abc', 'R1S')`, uid); err != nil {
		t.Fatal(err)
	}
	s.Invalidate(uid)
	if st, _ := s.State(ctx, uid); st.TrialEnds != nil {
		t.Fatalf("an import row started the trial: %+v", st)
	}
	var truckAt time.Time
	if err := pool.QueryRowContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model) VALUES ($1, 'proonly-truck-1', 'R1S') RETURNING created_at`, uid).Scan(&truckAt); err != nil {
		t.Fatal(err)
	}
	s.Invalidate(uid)
	st, _ = s.State(ctx, uid)
	want := truckAt.Add(30 * dayD)
	if !st.Pro || st.Phase != PhaseTrial || st.TrialEnds == nil || !st.TrialEnds.Equal(want) {
		t.Fatalf("first truck: %+v, want a trial ending %v", st, want)
	}
	if end, ok, _ := s.FreeUntil(ctx, uid); !ok || !end.Equal(want) {
		t.Errorf("free until %v %v, want %v (Stripe bills from here)", end, ok, want)
	}

	// Grace keeps Pro, with the grace end reported and the lapse not yet shown.
	now = want.Add(time.Hour)
	s.Invalidate(uid)
	st, _ = s.State(ctx, uid)
	if !st.Pro || st.Phase != PhaseGrace || st.TrialGraceEnds == nil || !st.TrialGraceEnds.Equal(want.Add(7*dayD)) || st.EndedAt != nil {
		t.Fatalf("grace: %+v", st)
	}
	if !s.Pro(ctx, uid) {
		t.Error("Pro is false in grace")
	}
	// Paused: free.
	now = want.Add(8 * dayD)
	s.Invalidate(uid)
	st, _ = s.State(ctx, uid)
	if st.Pro || st.Phase != PhasePaused {
		t.Fatalf("paused: %+v", st)
	}
	// Subscribing resumes it within the cache's TTL or at once with Invalidate.
	if _, err := pool.ExecContext(ctx, `INSERT INTO entitlements (user_id, source, status, current_period_end, external_id) VALUES ($1, 'stripe', 'active', $2, 'sub_proonly_1')`, uid, now.Add(30*dayD)); err != nil {
		t.Fatal(err)
	}
	s.Invalidate(uid)
	if st, _ := s.State(ctx, uid); !st.Pro || st.Phase != PhasePro || st.Source != SourceStripe {
		t.Fatalf("subscribed: %+v", st)
	}

	// The model off changes nothing: the same account with no switch is a free one.
	off := New(pool, Config{Billing: true})
	off.now = func() time.Time { return want.Add(8 * dayD) }
	if _, err := pool.ExecContext(ctx, `DELETE FROM entitlements WHERE user_id = $1`, uid); err != nil {
		t.Fatal(err)
	}
	if st, _ := off.State(ctx, uid); st.Pro || st.Phase != "" {
		t.Fatalf("model off: %+v, want free with no phase", st)
	}
}
