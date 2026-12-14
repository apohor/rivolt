//go:build integration

package billingmail

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/entitlements"
	"github.com/apohor/rivolt/internal/testpg"
)

// The plan emails over real rows: the SQL narrows to the right accounts, the policy decides, and two replicas running at once send each
// email once. Accounts are placed in time by their created_at and their first truck's created_at, relative to a switch 100 days ago.
func TestPlanEmailsAgainstPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, testpg.DSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	now := time.Now().UTC().Truncate(time.Microsecond)
	p := entitlements.Policy{From: now.Add(-100 * day), Trial: 30 * day, Grace: 7 * day}

	mk := func(name string, created, truck time.Time, verified bool, rows ...string) uuid.UUID {
		t.Helper()
		uid, err := db.EnsureUser(ctx, pool, "plan-"+name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.ExecContext(ctx, `UPDATE users SET email = $2, email_verified = $3, created_at = $4 WHERE id = $1`, uid, name+"@plan.example.test", verified, created); err != nil {
			t.Fatal(err)
		}
		if !truck.IsZero() {
			if _, err := pool.ExecContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model, created_at) VALUES ($1, $2, 'R1S', $3)`, uid, "plan-truck-"+name, truck); err != nil {
				t.Fatal(err)
			}
		}
		return uid
	}
	ent := func(uid uuid.UUID, source string, end time.Time) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, `INSERT INTO entitlements (user_id, source, status, current_period_end) VALUES ($1, $2, 'active', $3)`, uid, source, end); err != nil {
			t.Fatal(err)
		}
	}
	trialing := mk("trialing", now.Add(-30*day), now.Add(-26*day), true)      // 4 days of trial left
	early := mk("early", now.Add(-30*day), now.Add(-20*day), true)            // 10 days left: not yet
	paused := mk("paused", now.Add(-50*day), now.Add(-38*day), true)          // trial and grace ran out a day ago
	longPaused := mk("longpaused", now.Add(-90*day), now.Add(-80*day), true)  // paused 43 days ago: not told late
	unverified := mk("unverified", now.Add(-30*day), now.Add(-26*day), false) // no verified address
	grandfathered := mk("grandfathered", now.Add(-200*day), now.Add(-150*day), true)
	founding := mk("founding", now.Add(-200*day), now.Add(-150*day), true)
	ent(founding, "founding", now.Add(100*day)) // in its free year
	foundingOver := mk("foundingover", now.Add(-200*day), now.Add(-150*day), true)
	ent(foundingOver, "founding", now.Add(-8*day)) // its year and grace ran out a day ago
	payer := mk("payer", now.Add(-30*day), now.Add(-26*day), true)
	ent(payer, "stripe", now.Add(300*day))
	lapsed := mk("lapsed", now.Add(-200*day), now.Add(-150*day), true) // grandfathered, subscribed, lapsed 2 days ago: free tier, never paused
	ent(lapsed, "stripe", now.Add(-2*day))
	paidGrace := mk("paidgrace", now.Add(-60*day), now.Add(-55*day), true) // new account, subscription ended 2 days ago: in its grace
	ent(paidGrace, "stripe", now.Add(-2*day))
	paidOver := mk("paidover", now.Add(-60*day), now.Add(-55*day), true) // new account, subscription ended 8 days ago: grace ran out a day ago
	ent(paidOver, "stripe", now.Add(-8*day))

	store := PGPlan{DB: pool}
	ids := func(rs []Recipient) map[uuid.UUID]bool {
		out := map[uuid.UUID]bool{}
		for _, r := range rs {
			out[r.UserID] = true
		}
		return out
	}
	tc, err := store.TrialEndingCandidates(ctx, p, now)
	if err != nil {
		t.Fatal(err)
	}
	got := ids(tc)
	if !got[trialing] || !got[payer] || got[early] || got[unverified] || got[grandfathered] || got[founding] || got[paused] {
		t.Errorf("trial-ending candidates %v", got)
	}
	pc, err := store.PausedCandidates(ctx, p, now)
	if err != nil {
		t.Fatal(err)
	}
	got = ids(pc)
	if !got[paused] || !got[longPaused] || !got[foundingOver] || !got[paidOver] || got[paidGrace] || got[trialing] || got[grandfathered] || got[lapsed] || got[founding] || got[payer] || got[unverified] {
		t.Errorf("paused candidates %v", got)
	}

	mail := &recMailer{}
	job := func() *PlanJob {
		// Each replica has its own entitlements cache, as each pod does.
		svc := entitlements.New(pool, entitlements.Config{Billing: true, Policy: p})
		return &PlanJob{Policy: svc.ModelPolicy(), Store: store, Accounts: svc, Mailer: mail, Now: func() time.Time { return now }}
	}
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := job().RunOnce(ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	want := map[string]string{
		"trialing@plan.example.test":     "Your Rivolt Pro trial ends on",
		"paused@plan.example.test":       "Recording is paused",
		"foundingover@plan.example.test": "Recording is paused",
		"paidover@plan.example.test":     "Recording is paused",
	}
	if len(mail.sent) != len(want) {
		t.Errorf("two replicas sent %d messages, want %d: %+v", len(mail.sent), len(want), mail.sent)
	}
	for to, subject := range want {
		if ms := mail.to(to); len(ms) != 1 || !strings.HasPrefix(ms[0].Subject, subject) {
			t.Errorf("%s got %+v, want one %q", to, ms, subject)
		}
	}
	// Grandfathered free accounts never pause, so they get neither email; a founding account in its free year gets none either.
	for _, to := range []string{"grandfathered@plan.example.test", "lapsed@plan.example.test", "founding@plan.example.test", "payer@plan.example.test", "paidgrace@plan.example.test"} {
		if ms := mail.to(to); len(ms) != 0 {
			t.Errorf("%s got %+v", to, ms)
		}
	}
	var sent int
	if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM account_notices WHERE kind IN ($1, $2) AND email_sent_at IS NOT NULL AND shows_until <= now()`, KindTrialEnding, KindPaused).Scan(&sent); err != nil || sent != 4 {
		t.Errorf("%d sent rows (%v), want 4, none shown in the app", sent, err)
	}
	// Once each: a later run sends nothing more.
	if st, err := job().RunOnce(ctx); err != nil || st.Sent != 0 || len(mail.sent) != 4 {
		t.Errorf("second run: %+v %v, %d messages", st, err, len(mail.sent))
	}
	// The model off reads nothing and sends nothing.
	off := &PlanJob{Store: store, Accounts: entitlements.New(pool, entitlements.Config{Billing: true}), Mailer: mail}
	if st, err := off.RunOnce(ctx); err != nil || st != (Stats{}) {
		t.Errorf("model off: %+v %v", st, err)
	}
}
