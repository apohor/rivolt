//go:build integration

package stripebill

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/apohor/rivolt/internal/entitlements"
)

// graceRig is a Stripe-paid account whose renewal failed: a stripe row past_due with the period ended periodEndAgo ago, and a Stripe customer
// with one live subscription at the fake.
func graceRig(t *testing.T, name string, periodEndAgo time.Duration) (*rig, *fakeStripe, string) {
	t.Helper()
	r := newRig(t, name)
	if code := r.deliver("checkout_session_completed.json", nil); code != 200 {
		t.Fatalf("checkout: %d", code)
	}
	cust := "cus_" + r.uid.String()[:8]
	if _, err := r.pool.Exec(`
		INSERT INTO entitlements (user_id, source, status, current_period_end, external_id)
		VALUES ($1, 'stripe', 'past_due', now() - $2::interval, $3)
		ON CONFLICT (user_id, source) DO UPDATE SET status = 'past_due', current_period_end = EXCLUDED.current_period_end, grace_cancel_queued_at = NULL`,
		r.uid, periodEndAgo.String(), "sub_a"); err != nil {
		t.Fatal(err)
	}
	f := newFakeStripe(t)
	f.subs = map[string][][2]string{cust: {{"sub_a", "past_due"}}}
	return r, f, cust
}

func (r *rig) queuedCancels(cust string) int {
	var n int
	if err := r.pool.QueryRow(`SELECT count(*) FROM idp_delete_failures WHERE kind = 'stripe' AND username = $1`, "stripe:"+cust).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func closureFor(r *rig, f *fakeStripe, pending *int) *AccountClosure {
	return &AccountClosure{DB: r.pool, Client: &Client{BaseURL: f.srv.URL, SecretKey: testKey}, Report: func(p int, _ time.Duration) { *pending = p }}
}

// When the 7-day grace runs out the Stripe subscription is cancelled, once.
func TestGraceEndCancelsTheSubscriptionOnce(t *testing.T) {
	r, f, cust := graceRig(t, "grace-end", entitlements.Grace+time.Hour)
	var pending int
	c := closureFor(r, f, &pending)
	c.RetryOnce(context.Background())
	if strings.Join(f.deleted, ",") != "sub_a" || r.queuedCancels(cust) != 0 {
		t.Fatalf("after the sweep: cancelled=%v queued=%d, want sub_a cancelled and the queue empty", f.deleted, r.queuedCancels(cust))
	}
	// A second pass (another replica, the next tick) queues and cancels nothing more.
	f.subs[cust] = [][2]string{{"sub_a", "past_due"}} // as if Stripe still listed it
	f.deleted = nil
	c.RetryOnce(context.Background())
	if len(f.deleted) != 0 || r.queuedCancels(cust) != 0 {
		t.Errorf("a repeated pass cancelled %v / queued %d", f.deleted, r.queuedCancels(cust))
	}
	var marked bool
	_ = r.pool.QueryRow(`SELECT grace_cancel_queued_at IS NOT NULL FROM entitlements WHERE user_id = $1 AND source = 'stripe'`, r.uid).Scan(&marked)
	if !marked {
		t.Error("the row carries no queued mark")
	}
}

// Inside the grace nothing is queued, and a payment that clears a row leaves it uncancelled.
func TestInsideGraceQueuesNothing(t *testing.T) {
	r, f, cust := graceRig(t, "grace-inside", entitlements.Grace-time.Hour)
	var pending int
	closureFor(r, f, &pending).RetryOnce(context.Background())
	if len(f.deleted) != 0 || r.queuedCancels(cust) != 0 {
		t.Fatalf("inside the grace: cancelled=%v queued=%d", f.deleted, r.queuedCancels(cust))
	}
	// The payment succeeds: the webhook puts the row back to active with a new period; even long after the old end, nothing is queued.
	if _, err := r.pool.Exec(`UPDATE entitlements SET status = 'active', current_period_end = now() + interval '30 days' WHERE user_id = $1 AND source = 'stripe'`, r.uid); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(`UPDATE entitlements SET current_period_end = now() - interval '30 days' WHERE user_id = $1 AND source = 'stripe'`, r.uid); err != nil {
		t.Fatal(err)
	}
	closureFor(r, f, &pending).RetryOnce(context.Background())
	if len(f.deleted) != 0 || r.queuedCancels(cust) != 0 {
		t.Errorf("an active row was cancelled: %v queued=%d", f.deleted, r.queuedCancels(cust))
	}
}

// Stripe down: the cancel stays queued (counted in rivolt_stripe_cancel_pending) and the retrier repeats it until it works.
func TestGraceEndCancelRetriesWhenStripeIsDown(t *testing.T) {
	r, f, cust := graceRig(t, "grace-down", entitlements.Grace+time.Hour)
	f.fail = true
	var pending int
	c := closureFor(r, f, &pending)
	c.RetryOnce(context.Background())
	if r.queuedCancels(cust) != 1 || pending != 1 || len(f.deleted) != 0 {
		t.Fatalf("Stripe down: queued=%d pending=%d cancelled=%v, want the cancel kept and reported", r.queuedCancels(cust), pending, f.deleted)
	}
	// The sweep does not queue it again while it waits, and the account and customer are untouched.
	if _, err := r.pool.Exec(`UPDATE idp_delete_failures SET last_tried = now() - interval '2 hours' WHERE kind = 'stripe' AND username = $1`, "stripe:"+cust); err != nil {
		t.Fatal(err)
	}
	f.fail = false
	c.RetryOnce(context.Background())
	if r.queuedCancels(cust) != 0 || pending != 0 || strings.Join(f.deleted, ",") != "sub_a" || len(f.customersDeleted) != 0 {
		t.Errorf("Stripe back: queued=%d pending=%d cancelled=%v customerDeleted=%v", r.queuedCancels(cust), pending, f.deleted, f.customersDeleted)
	}
}

// A payment after the grace queued the cancel but before it ran does not re-arm the sweep: the webhook that sets the row active clears the
// mark, and a later failure can queue again.
func TestActiveWebhookClearsTheMark(t *testing.T) {
	r, f, cust := graceRig(t, "grace-clear", entitlements.Grace+time.Hour)
	var pending int
	closureFor(r, f, &pending).RetryOnce(context.Background())
	if code := r.deliver("subscription_created_active.json", nil); code != 200 {
		t.Fatalf("webhook: %d", code)
	}
	var marked bool
	_ = r.pool.QueryRow(`SELECT grace_cancel_queued_at IS NOT NULL FROM entitlements WHERE user_id = $1 AND source = 'stripe'`, r.uid).Scan(&marked)
	if marked {
		t.Error("an active row keeps the queued mark")
	}
	_ = cust
}

// A person who subscribed again after the grace (a new live subscription B on the same customer) keeps B: the grace cancel is only for the
// subscription that was past due.
func TestGraceCancelLeavesANewSubscriptionAlone(t *testing.T) {
	r, f, cust := graceRig(t, "grace-new-sub", entitlements.Grace+time.Hour)
	f.fail = true
	var pending int
	c := closureFor(r, f, &pending)
	c.RetryOnce(context.Background()) // queued, Stripe down
	f.fail = false
	f.subs[cust] = [][2]string{{"sub_a", "past_due"}, {"sub_b", "active"}}
	if _, err := r.pool.Exec(`UPDATE idp_delete_failures SET last_tried = now() - interval '2 hours' WHERE kind = 'stripe' AND username = $1`, "stripe:"+cust); err != nil {
		t.Fatal(err)
	}
	c.RetryOnce(context.Background())
	if strings.Join(f.deleted, ",") != "sub_a" {
		t.Fatalf("cancelled %v, want only sub_a", f.deleted)
	}
}

// Paid at Stripe after the grace but before the cancel ran: nothing is cancelled and the row is resolved.
func TestGraceCancelSkipsASubscriptionPaidInTheMeantime(t *testing.T) {
	r, f, cust := graceRig(t, "grace-paid", entitlements.Grace+time.Hour)
	f.subs[cust] = [][2]string{{"sub_a", "active"}}
	var pending int
	closureFor(r, f, &pending).RetryOnce(context.Background())
	if len(f.deleted) != 0 || r.queuedCancels(cust) != 0 {
		t.Fatalf("cancelled %v queued=%d, want nothing cancelled and the row resolved", f.deleted, r.queuedCancels(cust))
	}
}
