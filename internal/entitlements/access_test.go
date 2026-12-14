package entitlements

import (
	"strings"
	"testing"
	"time"
)

const dayD = 24 * time.Hour

func TestParsePolicy(t *testing.T) {
	p, err := ParsePolicy("", "", "")
	if err != nil || p.On() || p.Trial != 30*dayD || p.Grace != 7*dayD {
		t.Fatalf("unset: %+v %v, want off with 30 and 7 days", p, err)
	}
	p, err = ParsePolicy("2026-12-20T10:00:00-06:00", "14", "3")
	if err != nil || !p.On() || p.From != time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC) || p.Trial != 14*dayD || p.Grace != 3*dayD {
		t.Fatalf("set: %+v %v", p, err)
	}
	for _, c := range [][3]string{{"tomorrow", "", ""}, {"", "0", ""}, {"", "91", ""}, {"", "", "x"}, {"", "", "-1"}} {
		if _, err := ParsePolicy(c[0], c[1], c[2]); err == nil || !strings.Contains(err.Error(), "RIVOLT_") {
			t.Errorf("%v: err = %v, want a refusal naming the setting", c, err)
		}
	}
}

// accessCase is one account's situation; the unit test and the SQL parity test (integration) both run every case.
type accessCase struct {
	name    string
	rows    []Row
	created time.Time
	truck   time.Time
	now     time.Time
	phase   string
	graceTo time.Time
}

// accessCases are the cases for a policy switching at S with a 30-day trial and a 7-day grace.
func accessCases(S time.Time) []accessCase {
	before, after := S.Add(-dayD), S.Add(dayD)
	truck := after.Add(2 * dayD) // first truck
	trialEnd := truck.Add(30 * dayD)
	founding := func(end time.Time) Row { return Row{Source: SourceFounding, Status: StatusActive, PeriodEnd: &end} }
	stripe := func(end time.Time) Row { return Row{Source: SourceStripe, Status: StatusActive, PeriodEnd: &end} }
	return []accessCase{
		{"model off is no phase", nil, after, truck, trialEnd, "", time.Time{}},
		{"grandfathered free", nil, before, time.Time{}, trialEnd.Add(100 * dayD), PhaseFree, time.Time{}},
		{"grandfathered subscriber", []Row{stripe(trialEnd.Add(dayD))}, before, time.Time{}, trialEnd, PhasePro, time.Time{}},
		{"grandfathered who cancelled returns to free", []Row{stripe(trialEnd.Add(-dayD))}, before, time.Time{}, trialEnd, PhaseFree, time.Time{}},
		{"unknown creation time counts as grandfathered", nil, time.Time{}, time.Time{}, trialEnd.Add(99 * dayD), PhaseFree, time.Time{}},
		{"new account, no truck yet: trial with no end", nil, after, time.Time{}, after.Add(200 * dayD), PhaseTrial, time.Time{}},
		{"new account on its first truck", nil, after, truck, truck.Add(dayD), PhaseTrial, time.Time{}},
		{"trial: last second", nil, after, truck, trialEnd.Add(-time.Second), PhaseTrial, time.Time{}},
		{"trial: the end instant is grace", nil, after, truck, trialEnd, PhaseGrace, trialEnd.Add(7 * dayD)},
		{"grace: last second", nil, after, truck, trialEnd.Add(7*dayD - time.Second), PhaseGrace, trialEnd.Add(7 * dayD)},
		{"grace over: paused", nil, after, truck, trialEnd.Add(7 * dayD), PhasePaused, time.Time{}},
		{"created exactly at S gets the trial", nil, S, truck, truck.Add(dayD), PhaseTrial, time.Time{}},
		{"subscribed during the trial", []Row{stripe(trialEnd.Add(60 * dayD))}, after, truck, trialEnd.Add(dayD), PhasePro, time.Time{}},
		{"subscription lapsed after the trial: grace from its end", []Row{stripe(trialEnd.Add(20 * dayD))}, after, truck, trialEnd.Add(21 * dayD), PhaseGrace, trialEnd.Add(27 * dayD)},
		{"subscription lapsed: grace over, paused", []Row{stripe(trialEnd.Add(20 * dayD))}, after, truck, trialEnd.Add(27 * dayD), PhasePaused, time.Time{}},
		{"stripe cancelled at period end: grace, last second", []Row{{Source: SourceStripe, Status: StatusActive, CancelAtPeriodEnd: true, PeriodEnd: ptr(trialEnd.Add(40 * dayD))}}, after, truck, trialEnd.Add(47*dayD - time.Second), PhaseGrace, trialEnd.Add(47 * dayD)},
		{"stripe cancelled at period end: paused after the grace", []Row{{Source: SourceStripe, Status: StatusActive, CancelAtPeriodEnd: true, PeriodEnd: ptr(trialEnd.Add(40 * dayD))}}, after, truck, trialEnd.Add(47 * dayD), PhasePaused, time.Time{}},
		{"stripe subscription ended (deleted): grace from its period end", []Row{{Source: SourceStripe, Status: StatusEnded, PeriodEnd: ptr(trialEnd.Add(40 * dayD)), UpdatedAt: trialEnd.Add(40 * dayD)}}, after, truck, trialEnd.Add(41 * dayD), PhaseGrace, trialEnd.Add(47 * dayD)},
		{"apple expiry: grace", []Row{{Source: SourceApple, Status: StatusActive, PeriodEnd: ptr(trialEnd.Add(40 * dayD))}}, after, truck, trialEnd.Add(40 * dayD), PhaseGrace, trialEnd.Add(47 * dayD)},
		{"apple expiry: paused after the grace", []Row{{Source: SourceApple, Status: StatusEnded, PeriodEnd: ptr(trialEnd.Add(40 * dayD)), UpdatedAt: trialEnd.Add(40 * dayD)}}, after, truck, trialEnd.Add(47 * dayD), PhasePaused, time.Time{}},
		{"payment failed, its payment grace over: the grace follows it", []Row{{Source: SourceStripe, Status: StatusPastDue, PeriodEnd: ptr(trialEnd.Add(40 * dayD))}}, after, truck, trialEnd.Add(48 * dayD), PhaseGrace, trialEnd.Add(54 * dayD)},
		{"payment failed: paused after both graces", []Row{{Source: SourceStripe, Status: StatusPastDue, PeriodEnd: ptr(trialEnd.Add(40 * dayD))}}, after, truck, trialEnd.Add(54 * dayD), PhasePaused, time.Time{}},
		{"founding who subscribed and cancelled: grace from the subscription's end", []Row{founding(S.Add(300 * dayD)), stripe(S.Add(400 * dayD))}, before, time.Time{}, S.Add(403 * dayD), PhaseGrace, S.Add(407 * dayD)},
		{"founding who subscribed and cancelled: paused after the grace", []Row{founding(S.Add(300 * dayD)), stripe(S.Add(400 * dayD))}, before, time.Time{}, S.Add(407 * dayD), PhasePaused, time.Time{}},
		{"grandfathered subscriber cancelled: free at once, no grace", []Row{{Source: SourceStripe, Status: StatusActive, CancelAtPeriodEnd: true, PeriodEnd: ptr(S.Add(40 * dayD))}}, before, time.Time{}, S.Add(40 * dayD), PhaseFree, time.Time{}},
		{"grandfathered apple expiry: free", []Row{{Source: SourceApple, Status: StatusEnded, PeriodEnd: ptr(S.Add(40 * dayD)), UpdatedAt: S.Add(40 * dayD)}}, before, time.Time{}, S.Add(41 * dayD), PhaseFree, time.Time{}},
		{"grandfathered payment failure beyond its grace: free", []Row{{Source: SourceStripe, Status: StatusPastDue, PeriodEnd: ptr(S.Add(40 * dayD))}}, before, time.Time{}, S.Add(48 * dayD), PhaseFree, time.Time{}},
		{"a grant outlasts the trial", []Row{{Source: SourceGrant, Status: StatusActive}}, after, truck, trialEnd.Add(100 * dayD), PhasePro, time.Time{}},
		{"founding running", []Row{founding(S.Add(300 * dayD))}, before, time.Time{}, S.Add(299 * dayD), PhasePro, time.Time{}},
		{"founding end: grace, no second trial", []Row{founding(S.Add(300 * dayD))}, before, time.Time{}, S.Add(300 * dayD), PhaseGrace, S.Add(307 * dayD)},
		{"founding grace over: paused", []Row{founding(S.Add(300 * dayD))}, before, time.Time{}, S.Add(307 * dayD), PhasePaused, time.Time{}},
		{"founding that ended before S took nothing at S: grandfathered free", []Row{{Source: SourceFounding, Status: StatusActive, PeriodEnd: ptr(S.Add(-10 * dayD))}}, before, time.Time{}, S.Add(dayD), PhaseFree, time.Time{}},
		{"founding revoked before S: grandfathered free", []Row{{Source: SourceFounding, Status: StatusEnded, UpdatedAt: S.Add(-3 * dayD)}}, before, time.Time{}, S.Add(dayD), PhaseFree, time.Time{}},
		{"grant on a new account ends into grace", []Row{{Source: SourceGrant, Status: StatusActive, PeriodEnd: ptr(truck.Add(40 * dayD))}}, after, truck, truck.Add(41 * dayD), PhaseGrace, truck.Add(47 * dayD)},
		{"grant on a grandfathered account ends into free", []Row{{Source: SourceGrant, Status: StatusActive, PeriodEnd: ptr(S.Add(5 * dayD))}}, before, time.Time{}, S.Add(6 * dayD), PhaseFree, time.Time{}},
		{"paid past due inside its grace keeps a new account recording after the trial", []Row{{Source: SourceStripe, Status: StatusPastDue, PeriodEnd: ptr(trialEnd.Add(-2 * dayD))}}, after, truck, trialEnd.Add(3 * dayD), PhasePro, time.Time{}},
		{"paid past due beyond its grace, after the trial grace: paused", []Row{{Source: SourceStripe, Status: StatusPastDue, PeriodEnd: ptr(trialEnd.Add(-20 * dayD))}}, after, truck, trialEnd.Add(8 * dayD), PhasePaused, time.Time{}},
		{"an ended subscription row with a future end grants nothing: paused after grace", []Row{{Source: SourceStripe, Status: StatusEnded, PeriodEnd: ptr(trialEnd.Add(90 * dayD)), UpdatedAt: trialEnd.Add(-dayD)}}, after, truck, trialEnd.Add(8 * dayD), PhasePaused, time.Time{}},
		{"an ended subscription row with a future end: still paused once that end has passed (no second grace)", []Row{{Source: SourceStripe, Status: StatusEnded, PeriodEnd: ptr(trialEnd.Add(90 * dayD)), UpdatedAt: trialEnd.Add(-dayD)}}, after, truck, trialEnd.Add(92 * dayD), PhasePaused, time.Time{}},
		{"refund: grace from the refund", []Row{{Source: SourceStripe, Status: StatusEnded, PeriodEnd: ptr(trialEnd.Add(40 * dayD)), UpdatedAt: trialEnd.Add(10 * dayD)}}, after, truck, trialEnd.Add(12 * dayD), PhaseGrace, trialEnd.Add(17 * dayD)},
		{"refund: paused after its grace", []Row{{Source: SourceStripe, Status: StatusEnded, PeriodEnd: ptr(trialEnd.Add(40 * dayD)), UpdatedAt: trialEnd.Add(10 * dayD)}}, after, truck, trialEnd.Add(17 * dayD), PhasePaused, time.Time{}},
		{"refund: still paused after the refunded period's end", []Row{{Source: SourceStripe, Status: StatusEnded, PeriodEnd: ptr(trialEnd.Add(40 * dayD)), UpdatedAt: trialEnd.Add(10 * dayD)}}, after, truck, trialEnd.Add(42 * dayD), PhasePaused, time.Time{}},
		{"apple refund or revoke: grace from the revoke", []Row{{Source: SourceApple, Status: StatusEnded, PeriodEnd: ptr(trialEnd.Add(300 * dayD)), UpdatedAt: trialEnd.Add(20 * dayD)}}, after, truck, trialEnd.Add(22 * dayD), PhaseGrace, trialEnd.Add(27 * dayD)},
		{"apple refund or revoke: still paused after the year's end", []Row{{Source: SourceApple, Status: StatusEnded, PeriodEnd: ptr(trialEnd.Add(300 * dayD)), UpdatedAt: trialEnd.Add(20 * dayD)}}, after, truck, trialEnd.Add(301 * dayD), PhasePaused, time.Time{}},
		{"payment failed, then cancelled with a period end ahead: paused, not back in grace at that end", []Row{{Source: SourceStripe, Status: StatusEnded, PeriodEnd: ptr(trialEnd.Add(70 * dayD)), UpdatedAt: trialEnd.Add(47 * dayD)}}, after, truck, trialEnd.Add(72 * dayD), PhasePaused, time.Time{}},
		{"an ended row updated after its period end stops at that end", []Row{{Source: SourceStripe, Status: StatusEnded, PeriodEnd: ptr(trialEnd.Add(40 * dayD)), UpdatedAt: trialEnd.Add(45 * dayD)}}, after, truck, trialEnd.Add(47*dayD - time.Second), PhaseGrace, trialEnd.Add(47 * dayD)},
		{"two trucks: the first one starts the trial", nil, after, truck, trialEnd.Add(-dayD), PhaseTrial, time.Time{}},
		{"founding who subscribed keeps going", []Row{founding(S.Add(300 * dayD)), stripe(S.Add(500 * dayD))}, before, time.Time{}, S.Add(400 * dayD), PhasePro, time.Time{}},
		{"founding revoked early: grace from the revoke", []Row{{Source: SourceFounding, Status: StatusEnded, UpdatedAt: S.Add(10 * dayD)}}, before, time.Time{}, S.Add(12 * dayD), PhaseGrace, S.Add(17 * dayD)},
	}
}

// Every group in every phase, at the clock's edges.
func TestAccessFor(t *testing.T) {
	S := t0
	p := Policy{From: S, Trial: 30 * dayD, Grace: 7 * dayD}
	for _, c := range accessCases(S) {
		pol := p
		if c.name == "model off is no phase" {
			pol = Policy{}
		}
		rows := pol.WithTrial(c.rows, c.created, c.truck)
		got := pol.AccessFor(rows, c.created, c.now)
		if got.Phase != c.phase {
			t.Errorf("%s: phase %q, want %q", c.name, got.Phase, c.phase)
			continue
		}
		if c.graceTo.IsZero() != (got.GraceEnds == nil) || (got.GraceEnds != nil && !got.GraceEnds.Equal(c.graceTo)) {
			t.Errorf("%s: grace ends %v, want %v", c.name, got.GraceEnds, c.graceTo)
		}
	}
}

// The grace after a subscription names it, so the banner can say the subscription ended (not the trial).
func TestGraceSourceIsTheRowThatEndedLast(t *testing.T) {
	p := Policy{From: t0, Trial: 30 * dayD, Grace: 7 * dayD}
	created, truck := t0.Add(dayD), t0.Add(2*dayD)
	trialEnd := truck.Add(30 * dayD)
	end := trialEnd.Add(40 * dayD)
	for _, src := range []string{SourceStripe, SourceApple} {
		rows := p.WithTrial([]Row{{Source: src, Status: StatusActive, PeriodEnd: &end}}, created, truck)
		if got := p.AccessFor(rows, created, end.Add(dayD)); got.Phase != PhaseGrace || got.GraceSource != src {
			t.Errorf("%s ended: %+v, want grace from %s", src, got, src)
		}
	}
	// A subscription that ended inside the trial: the trial ends later, so the grace is the trial's.
	early := truck.Add(5 * dayD)
	rows := p.WithTrial([]Row{{Source: SourceStripe, Status: StatusActive, PeriodEnd: &early}}, created, truck)
	if got := p.AccessFor(rows, created, trialEnd.Add(dayD)); got.Phase != PhaseGrace || got.GraceSource != SourceTrial {
		t.Errorf("stripe ended in the trial: %+v, want grace from the trial", got)
	}
}

func TestWithTrialLeavesOtherAccountsAlone(t *testing.T) {
	p := Policy{From: t0, Trial: 30 * dayD, Grace: 7 * dayD}
	if rows := p.WithTrial(nil, t0.Add(-time.Second), t0); len(rows) != 0 {
		t.Errorf("an account created before S got a trial: %+v", rows)
	}
	if rows := (Policy{}).WithTrial(nil, t0.Add(dayD), t0); len(rows) != 0 {
		t.Errorf("the model off added a trial: %+v", rows)
	}
	end := t0.Add(5 * dayD)
	real := []Row{{Source: SourceTrial, Status: StatusActive, PeriodEnd: &end}}
	if rows := p.WithTrial(real, t0.Add(dayD), t0.Add(dayD)); len(rows) != 1 || !rows[0].PeriodEnd.Equal(end) {
		t.Errorf("a real trial row was replaced: %+v", rows)
	}
	// The synthetic row feeds checkout: a running trial's end is what billing waits for, and one with no truck yet has none.
	rows := p.WithTrial(nil, t0.Add(dayD), t0.Add(2*dayD))
	if e, ok := ActiveFreeEnd(rows, t0.Add(3*dayD)); !ok || !e.Equal(t0.Add(32*dayD)) {
		t.Errorf("free end = %v %v, want day 32", e, ok)
	}
	if _, ok := ActiveFreeEnd(p.WithTrial(nil, t0.Add(dayD), time.Time{}), t0.Add(3*dayD)); ok {
		t.Error("a trial that has not started has an end")
	}
}

func ptr(t time.Time) *time.Time { return &t }

// The switch instant is held to the microsecond, the precision Postgres keeps, so the Go and SQL sides cannot disagree on the instant itself.
func TestParsePolicyTruncatesToMicroseconds(t *testing.T) {
	p, err := ParsePolicy("2026-12-20T16:00:00.123456789Z", "", "")
	if err != nil || p.From.Nanosecond() != 123456000 {
		t.Fatalf("%v %v", p.From, err)
	}
}

// PausedSince is set exactly for the paused cases, and says when the grace (or a paid row's own grace) ran out.
func TestPausedSince(t *testing.T) {
	S := t0
	p := Policy{From: S, Trial: 30 * dayD, Grace: 7 * dayD}
	for _, c := range accessCases(S) {
		pol := p
		if c.name == "model off is no phase" {
			pol = Policy{}
		}
		rows := pol.WithTrial(c.rows, c.created, c.truck)
		since, ok := pol.PausedSince(rows, c.created, c.now)
		if ok != (c.phase == PhasePaused) {
			t.Errorf("%s: paused since %v %v, phase %q", c.name, since, ok, c.phase)
		}
		if ok && (since.After(c.now) || since.IsZero()) {
			t.Errorf("%s: paused since %v, after now %v", c.name, since, c.now)
		}
	}
	created, truck := S.Add(dayD), S.Add(3*dayD)
	trialEnd := truck.Add(30 * dayD)
	if since, ok := p.PausedSince(p.WithTrial(nil, created, truck), created, trialEnd.Add(20*dayD)); !ok || !since.Equal(trialEnd.Add(7*dayD)) {
		t.Errorf("trial ran out: %v %v, want the end of its grace", since, ok)
	}
	// A subscription that lapses after the trial's grace pauses the account at its own end plus the grace, not before.
	lapse := trialEnd.Add(30 * dayD)
	rows := p.WithTrial([]Row{{Source: SourceStripe, Status: StatusActive, PeriodEnd: &lapse}}, created, truck)
	if _, ok := p.PausedSince(rows, created, lapse.Add(dayD)); ok {
		t.Error("lapsed subscription paused inside its grace")
	}
	if since, ok := p.PausedSince(rows, created, lapse.Add(8*dayD)); !ok || !since.Equal(lapse.Add(7*dayD)) {
		t.Errorf("lapsed subscription: %v %v, want %v", since, ok, lapse.Add(7*dayD))
	}
	// A past-due one pauses at the end of its payment grace plus the grace.
	rows = p.WithTrial([]Row{{Source: SourceStripe, Status: StatusPastDue, PeriodEnd: &lapse}}, created, truck)
	if since, ok := p.PausedSince(rows, created, lapse.Add(20*dayD)); !ok || !since.Equal(lapse.Add(Grace+7*dayD)) {
		t.Errorf("past due: %v %v, want %v", since, ok, lapse.Add(Grace+7*dayD))
	}
	// An Apple subscription that expired the same way.
	rows = p.WithTrial([]Row{{Source: SourceApple, Status: StatusEnded, PeriodEnd: &lapse, UpdatedAt: lapse}}, created, truck)
	if since, ok := p.PausedSince(rows, created, lapse.Add(9*dayD)); !ok || !since.Equal(lapse.Add(7*dayD)) {
		t.Errorf("apple expired: %v %v, want %v", since, ok, lapse.Add(7*dayD))
	}
	// A founding account pauses at its end plus the grace.
	fEnd := S.Add(300 * dayD)
	if since, ok := p.PausedSince([]Row{{Source: SourceFounding, Status: StatusActive, PeriodEnd: &fEnd}}, S.Add(-dayD), fEnd.Add(10*dayD)); !ok || !since.Equal(fEnd.Add(7*dayD)) {
		t.Errorf("founding: %v %v", since, ok)
	}
}
