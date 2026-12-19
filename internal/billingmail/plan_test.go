package billingmail

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/email"
	"github.com/apohor/rivolt/internal/emailshell"
	"github.com/apohor/rivolt/internal/entitlements"
	"github.com/apohor/rivolt/internal/launchnotice"
)

// The switch instant of these tests, and a policy with the default 30-day trial and 7-day grace.
var (
	planS      = time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	planPolicy = entitlements.Policy{From: planS, Trial: 30 * day, Grace: 7 * day}
)

// account is one account's situation for the selection table.
type account struct {
	rows    []entitlements.Row
	created time.Time
	truck   time.Time // first real truck; zero: none yet
}

// modelRows is what entitlements.Service.Account returns: the real rows plus the synthetic trial.
func (a account) modelRows(p entitlements.Policy) []entitlements.Row {
	return p.WithTrial(a.rows, a.created, a.truck)
}

// Who gets which email, and who gets none. The trial of a new account starts at its first truck; it ends 30 days later, the grace 7 days
// after that, and then recording pauses.
func TestPlanEmailSelection(t *testing.T) {
	created := planS.Add(day)
	truck := created.Add(2 * day)
	trialEnd := truck.Add(30 * day)
	pausedAt := trialEnd.Add(7 * day)
	founding := func(end time.Time) entitlements.Row {
		return entitlements.Row{Source: entitlements.SourceFounding, Status: entitlements.StatusActive, PeriodEnd: &end}
	}
	stripe := func(end time.Time) entitlements.Row {
		return entitlements.Row{Source: entitlements.SourceStripe, Status: entitlements.StatusActive, PeriodEnd: &end}
	}
	newAcct := account{created: created, truck: truck}
	for _, c := range []struct {
		name      string
		policy    entitlements.Policy
		acct      account
		now       time.Time
		trialDays int    // the trial-ending email's days left (0: today); -1: not owed
		pausedOn  string // the paused email's date; "": not owed
	}{
		{"model off: nothing", entitlements.Policy{}, newAcct, trialEnd.Add(-3 * day), -1, ""},
		{"model off, long after the trial: nothing", entitlements.Policy{}, newAcct, pausedAt.Add(day), -1, ""},
		{"trial with 10 days left: not yet", planPolicy, newAcct, trialEnd.Add(-10 * day), -1, ""},
		{"trial with 8 calendar days left: not yet", planPolicy, newAcct, trialEnd.Add(-8 * day), -1, ""},
		{"7 calendar days left, a few hours over 7 days: due", planPolicy, newAcct, trialEnd.Add(-7*day - 3*time.Hour), 7, ""},
		{"trial with exactly 7 days left", planPolicy, newAcct, trialEnd.Add(-7 * day), 7, ""},
		{"trial with 3.5 days left counts calendar days: 3", planPolicy, newAcct, trialEnd.Add(-84 * time.Hour), 3, ""},
		{"trial's last second, same day: today", planPolicy, newAcct, trialEnd.Add(-time.Second), 0, ""},
		{"new account with no truck: the trial has no end to announce", planPolicy, account{created: created}, created.Add(200 * day), -1, ""},
		{"grace: neither", planPolicy, newAcct, trialEnd.Add(3 * day), -1, ""},
		{"paused this instant", planPolicy, newAcct, pausedAt, -1, pausedAt.Format("2006-01-02")},
		{"paused 6 days ago", planPolicy, newAcct, pausedAt.Add(6 * day), -1, pausedAt.Format("2006-01-02")},
		{"paused over 7 days ago: not told late", planPolicy, newAcct, pausedAt.Add(7*day + time.Second), -1, ""},
		{"subscribed during the trial: neither", planPolicy, account{rows: []entitlements.Row{stripe(trialEnd.Add(300 * day))}, created: created, truck: truck}, trialEnd.Add(-3 * day), -1, ""},
		{"subscribed, still paying after the trial: neither", planPolicy, account{rows: []entitlements.Row{stripe(trialEnd.Add(300 * day))}, created: created, truck: truck}, pausedAt.Add(day), -1, ""},
		{"subscription lapsed after the trial, in its grace: neither", planPolicy, account{rows: []entitlements.Row{stripe(pausedAt.Add(20 * day))}, created: created, truck: truck}, pausedAt.Add(21 * day), -1, ""},
		{"subscription lapsed after the trial: paused on its end plus the grace", planPolicy, account{rows: []entitlements.Row{stripe(pausedAt.Add(20 * day))}, created: created, truck: truck}, pausedAt.Add(28 * day), -1, pausedAt.Add(27 * day).Format("2006-01-02")},
		{"payment failed after the trial: paused after its payment grace and the grace", planPolicy, account{rows: []entitlements.Row{{Source: entitlements.SourceStripe, Status: entitlements.StatusPastDue, PeriodEnd: ptrT(pausedAt.Add(20 * day))}}, created: created, truck: truck}, pausedAt.Add(35 * day), -1, pausedAt.Add(34 * day).Format("2006-01-02")},
		{"grandfathered free, any time: neither", planPolicy, account{created: planS.Add(-day), truck: planS.Add(-day)}, pausedAt.Add(day), -1, ""},
		{"grandfathered free at its would-be trial end: neither", planPolicy, account{created: planS.Add(-day), truck: planS.Add(-day)}, planS.Add(26 * day), -1, ""},
		{"grandfathered who cancelled: neither", planPolicy, account{rows: []entitlements.Row{stripe(planS.Add(10 * day))}, created: planS.Add(-day)}, planS.Add(12 * day), -1, ""},
		{"founding in its free year: neither", planPolicy, account{rows: []entitlements.Row{founding(planS.Add(300 * day))}, created: planS.Add(-100 * day)}, planS.Add(296 * day), -1, ""},
		{"founding in its grace after the year: neither", planPolicy, account{rows: []entitlements.Row{founding(planS.Add(300 * day))}, created: planS.Add(-100 * day)}, planS.Add(303 * day), -1, ""},
		{"founding paused after the year and its grace", planPolicy, account{rows: []entitlements.Row{founding(planS.Add(300 * day))}, created: planS.Add(-100 * day)}, planS.Add(308 * day), -1, planS.Add(307 * day).Format("2006-01-02")},
		{"founding that stopped before the switch is grandfathered: neither", planPolicy, account{rows: []entitlements.Row{founding(planS.Add(-day))}, created: planS.Add(-400 * day)}, planS.Add(30 * day), -1, ""},
		{"a running grant: neither", planPolicy, account{rows: []entitlements.Row{{Source: entitlements.SourceGrant, Status: entitlements.StatusActive}}, created: created, truck: truck}, pausedAt.Add(day), -1, ""},
		{"unknown creation time counts as grandfathered: neither", planPolicy, account{truck: truck}, pausedAt.Add(day), -1, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			rows := c.acct.modelRows(c.policy)
			tp, tok := TrialEndingDue(c.policy, rows, c.acct.created, c.now)
			if (c.trialDays >= 0) != tok || (tok && tp.DaysLeft != c.trialDays) {
				t.Errorf("trial-ending: %+v %v, want days left %d", tp, tok, c.trialDays)
			}
			pp, pok := PausedDue(c.policy, rows, c.acct.created, c.now)
			if (c.pausedOn != "") != pok || (pok && pp.Since != c.pausedOn) {
				t.Errorf("paused: %+v %v, want %q", pp, pok, c.pausedOn)
			}
			if tok && pok {
				t.Error("one account owed both emails at once")
			}
		})
	}
}

// The trial-ending email states the trial's end, the grace's end and its length from the policy, not from a constant.
func TestTrialEndingParamsFollowThePolicy(t *testing.T) {
	p := entitlements.Policy{From: planS, Trial: 14 * day, Grace: 3 * day}
	created := planS.Add(time.Hour)
	truck := created.Add(time.Hour)
	rows := p.WithTrial(nil, created, truck)
	got, ok := TrialEndingDue(p, rows, created, truck.Add(10*day))
	want := TrialEndingParams{DaysLeft: 4, TrialEnds: truck.Add(14 * day).Format("2006-01-02"), GraceDays: 3, GraceEnds: truck.Add(17 * day).Format("2006-01-02")}
	if !ok || got != want {
		t.Errorf("%+v %v, want %+v", got, ok, want)
	}
}

func TestPlanEmailCopy(t *testing.T) {
	trial := TrialEndingParams{DaysLeft: 5, TrialEnds: "2027-02-12", GraceDays: 7, GraceEnds: "2027-02-19"}
	one := TrialEndingParams{DaysLeft: 1, TrialEnds: "2027-02-12", GraceDays: 1, GraceEnds: "2027-02-13"}
	paused := PausedParams{Since: "2027-02-19"}
	tt, ot, pt := RenderTrialEnding(trial), RenderTrialEnding(one), RenderPaused(paused)
	for _, want := range []string{
		"Your Pro trial ends in 5 days. Subscribe to keep recording your truck.",
		"Your trial ends on February 12, 2027. After that, Pro stays on for 7 more days, until February 19, 2027. Then recording pauses until you subscribe.",
		"Your history is kept: nothing is deleted, subscribing resumes recording and everything shows again, and the full export of everything stays free.",
		"$3.99 a month or $34.99 a year: https://rivolt.dev/settings#plan",
		"Export everything any time: https://rivolt.dev/settings#export",
	} {
		if !strings.Contains(tt, want) {
			t.Errorf("trial-ending email lacks %q:\n%s", want, tt)
		}
	}
	if !strings.Contains(ot, "ends in 1 day. ") || !strings.Contains(ot, "for 1 more day, ") {
		t.Errorf("one day left:\n%s", ot)
	}
	if today := RenderTrialEnding(TrialEndingParams{DaysLeft: 0, TrialEnds: "2027-02-12", GraceDays: 7, GraceEnds: "2027-02-19"}); !strings.Contains(today, "Your Pro trial ends today. Subscribe to keep recording your truck.") {
		t.Errorf("last day:\n%s", today)
	}
	for _, want := range []string{
		"Recording is paused. Your history is kept; subscribe and recording resumes and everything shows again.",
		"Since February 19, 2027, Rivolt has not recorded your truck's drives and charges",
		"Nothing is deleted.",
		"To resume recording, subscribe on your Plan card",
		"Export everything any time, free: https://rivolt.dev/settings#export",
	} {
		if !strings.Contains(pt, want) {
			t.Errorf("paused email lacks %q:\n%s", want, pt)
		}
	}
	if got := TrialEndingSubject(trial); got != "Your Rivolt Pro trial ends on February 12, 2027" {
		t.Errorf("trial-ending subject %q", got)
	}
	if got := PausedSubject(paused); got != "Recording is paused on your Rivolt account" {
		t.Errorf("paused subject %q", got)
	}
	for name, body := range map[string]string{"trial-ending": tt, "paused": pt} {
		for _, want := range []string{"https://rivolt.dev/terms", "https://rivolt.dev/privacy", "support@rivolt.dev", "Rivolt is not affiliated with Rivian."} {
			if !strings.Contains(body, want) {
				t.Errorf("%s email lacks the footer's %q", name, want)
			}
		}
		// Words of how the work is run, not of the product, and a raw billing-portal link (a forwarded email would be a bearer link).
		for _, bad := range []string{"draft", "TODO", "PR ", "review", "owner", "ledger", "docs/", "section ", "billing.stripe.com", "Unsubscribe", "free tier", "deleted after"} {
			if strings.Contains(strings.ToLower(body), strings.ToLower(bad)) {
				t.Errorf("%s email contains %q", name, bad)
			}
		}
		for _, r := range body {
			if r >= 0x2190 || unicode.Is(unicode.So, r) {
				t.Errorf("%s email contains the symbol %q", name, r)
			}
		}
	}
	// The HTML parts are the text in the shared shell, with the links live.
	for name, h := range map[string]string{"trial-ending": RenderTrialEndingHTML(trial), "paused": RenderPausedHTML(paused)} {
		if !emailshell.Branded(h) || !strings.Contains(h, `href="https://rivolt.dev/settings#plan"`) || !strings.Contains(h, `href="https://rivolt.dev/settings#export"`) {
			t.Errorf("%s HTML is not the shell with live links:\n%s", name, h)
		}
		if !strings.Contains(strings.ToLower(h), "nothing is deleted") || strings.Contains(h, "{{") {
			t.Errorf("%s HTML does not carry the text", name)
		}
	}
	// A notice kind fits account_notices' CHECK, is email-only (billing_*) and is a metric kind pre-created at 0.
	for _, k := range []string{KindTrialEnding, KindPaused} {
		if !noticeKindOK.MatchString(k) || !strings.HasPrefix(k, "billing_") {
			t.Errorf("kind %q", k)
		}
		found := false
		for _, m := range launchnotice.MetricKinds {
			found = found || m == k
		}
		if !found {
			t.Errorf("kind %q is not in launchnotice.MetricKinds", k)
		}
	}
}

func TestRenderPlanRefusesBadParams(t *testing.T) {
	for _, c := range []struct{ kind, raw string }{
		{KindTrialEnding, `not json`}, {KindTrialEnding, `{}`}, {KindTrialEnding, `{"days_left":-1,"trial_ends":"2027-01-01","grace_days":7,"grace_ends":"2027-01-08"}`},
		{KindPaused, `{}`}, {"billing_unknown", `{"since":"2027-01-01"}`},
	} {
		if _, _, _, ok := renderPlan(c.kind, []byte(c.raw)); ok {
			t.Errorf("renderPlan(%s, %s) succeeded", c.kind, c.raw)
		}
	}
}

// ---- the job over a fake store

// fakePlan is PlanStore in memory: the claim follows PGPlan.Claim (one holder, never after a send).
type fakePlan struct {
	mu        sync.Mutex
	trial     []Recipient
	paused    []Recipient
	lists     int
	claimed   map[string]bool
	sent      map[string]bool
	params    map[string]any
	claimFail bool
	refused   map[string]bool
}

func newFakePlan() *fakePlan {
	return &fakePlan{claimed: map[string]bool{}, sent: map[string]bool{}, params: map[string]any{}}
}

func (f *fakePlan) TrialEndingCandidates(context.Context, entitlements.Policy, time.Time) ([]Recipient, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	return f.unsent(f.trial, KindTrialEnding), nil
}

func (f *fakePlan) PausedCandidates(context.Context, entitlements.Policy, time.Time) ([]Recipient, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	return f.unsent(f.paused, KindPaused), nil
}

func (f *fakePlan) unsent(rs []Recipient, kind string) []Recipient {
	var out []Recipient
	for _, r := range rs {
		if !f.sent[r.UserID.String()+kind] {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakePlan) Claim(_ context.Context, uid uuid.UUID, kind string, params any, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.claimFail {
		return false, errors.New("db down")
	}
	k := uid.String() + kind
	if f.sent[k] || f.claimed[k] {
		return false, nil
	}
	f.claimed[k], f.params[k] = true, params
	return true, nil
}

func (f *fakePlan) MarkSent(_ context.Context, uid uuid.UUID, kind string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent[uid.String()+kind] = true
	return nil
}

func (f *fakePlan) ReleaseClaim(_ context.Context, uid uuid.UUID, kind string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.claimed, uid.String()+kind)
	return nil
}

func (f *fakePlan) MarkRefused(_ context.Context, uid uuid.UUID, kind string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refused == nil {
		f.refused = map[string]bool{}
	}
	k := uid.String() + kind
	f.refused[k], f.claimed[k] = true, true // a refused claim is held for good, like the SQL's infinity
	return nil
}

// fakeAccounts maps an account to its situation; an account in fail fails its read.
type fakeAccounts struct {
	p     entitlements.Policy
	accts map[uuid.UUID]account
	fail  map[uuid.UUID]bool
	reads int
	mu    sync.Mutex
}

func (f *fakeAccounts) Account(_ context.Context, uid uuid.UUID) ([]entitlements.Row, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.fail[uid] {
		return nil, time.Time{}, errors.New("lookup failed")
	}
	a := f.accts[uid]
	return a.modelRows(f.p), a.created, nil
}

type memMailer struct {
	mu   sync.Mutex
	sent []email.Message
	fail bool
	err  error // returned by Send when set (checked before fail)
}

func (m *memMailer) Send(_ context.Context, msg email.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	if m.fail {
		return errors.New("mail down")
	}
	m.sent = append(m.sent, msg)
	return nil
}

func (m *memMailer) count(to, subjectPrefix string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, s := range m.sent {
		if s.To == to && strings.HasPrefix(s.Subject, subjectPrefix) {
			n++
		}
	}
	return n
}

// A rig of accounts: one in its last trial week, one just paused, one grandfathered, one founding, one paying; the store lists all of
// them as candidates of both emails (it may over-list), so the policy alone decides.
type planRig struct {
	store                                         *fakePlan
	accts                                         *fakeAccounts
	mail                                          *memMailer
	now                                           time.Time
	trialing, paused, grandfathered, found, payer Recipient
}

func newPlanRig() *planRig {
	pausedTruck := planS.Add(2 * time.Hour)
	now := pausedTruck.Add(38 * day) // the paused account's trial and grace ended a day ago
	truck := now.Add(-26 * day)      // the trialing account has 4 days of trial left
	created := truck.Add(-time.Hour)
	r := &planRig{store: newFakePlan(), mail: &memMailer{}, now: now}
	mk := func(name string) Recipient { return Recipient{UserID: uuid.New(), Email: name + "@plan.example.test"} }
	r.trialing, r.paused, r.grandfathered, r.found, r.payer = mk("trialing"), mk("paused"), mk("grandfathered"), mk("founding"), mk("payer")
	fEnd, sEnd := planS.Add(300*day), now.Add(300*day)
	r.accts = &fakeAccounts{p: planPolicy, fail: map[uuid.UUID]bool{}, accts: map[uuid.UUID]account{
		r.trialing.UserID:      {created: created, truck: truck},
		r.paused.UserID:        {created: planS.Add(time.Hour), truck: pausedTruck},
		r.grandfathered.UserID: {created: planS.Add(-day), truck: planS.Add(-day)},
		r.found.UserID:         {created: planS.Add(-day), rows: []entitlements.Row{{Source: entitlements.SourceFounding, Status: entitlements.StatusActive, PeriodEnd: &fEnd}}},
		r.payer.UserID:         {created: created, truck: truck, rows: []entitlements.Row{{Source: entitlements.SourceStripe, Status: entitlements.StatusActive, PeriodEnd: &sEnd}}},
	}}
	all := []Recipient{r.trialing, r.paused, r.grandfathered, r.found, r.payer}
	r.store.trial, r.store.paused = all, all
	return r
}

func (r *planRig) job() *PlanJob {
	return &PlanJob{Policy: planPolicy, Store: r.store, Accounts: r.accts, Mailer: r.mail, Now: func() time.Time { return r.now }}
}

func TestPlanJobSendsEachEmailOnceToTheRightAccounts(t *testing.T) {
	r := newPlanRig()
	ctx := context.Background()
	st, err := r.job().RunOnce(ctx)
	if err != nil || st.Sent != 2 || st.Considered != 2 || st.Failed != 0 {
		t.Fatalf("first run: %+v %v, want 2 sent", st, err)
	}
	if r.mail.count(r.trialing.Email, "Your Rivolt Pro trial ends on") != 1 || r.mail.count(r.paused.Email, "Recording is paused") != 1 {
		t.Errorf("sent: %+v", r.mail.sent)
	}
	for _, other := range []Recipient{r.grandfathered, r.found, r.payer} {
		if r.mail.count(other.Email, "") != 0 {
			t.Errorf("%s got mail", other.Email)
		}
	}
	for _, m := range r.mail.sent {
		if m.HTML == "" || m.IdempotencyKey == "" || len(m.Headers) != 0 {
			t.Errorf("message %+v: want an HTML part, an idempotency key and no list headers (a service email)", m)
		}
	}
	if !strings.Contains(r.mail.sent[0].Text+r.mail.sent[1].Text, "Your Pro trial ends in 4 days.") {
		t.Errorf("days left not stated: %+v", r.mail.sent)
	}
	// Idempotent: later runs, days apart, send nothing more (the trial-ending account is now 1 day from its end).
	r.now = r.now.Add(3 * day)
	if st, _ := r.job().RunOnce(ctx); st.Sent != 0 {
		t.Errorf("second run sent %+v", st)
	}
	if len(r.mail.sent) != 2 {
		t.Errorf("%d messages after the second run, want 2", len(r.mail.sent))
	}
	// When that account's recording pauses, it gets its paused email, once.
	r.now = r.now.Add(10 * day)
	if st, _ := r.job().RunOnce(ctx); st.Sent != 1 || r.mail.count(r.trialing.Email, "Recording is paused") != 1 {
		t.Errorf("after the trial and grace: %+v", st)
	}
}

// N replicas run the job at the same moment over one store: each email still goes out once.
func TestPlanJobReplicasSendOnce(t *testing.T) {
	r := newPlanRig()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = r.job().RunOnce(context.Background())
		}()
	}
	wg.Wait()
	if len(r.mail.sent) != 2 || r.mail.count(r.trialing.Email, "") != 1 || r.mail.count(r.paused.Email, "") != 1 {
		t.Errorf("8 replicas sent %d messages, want 2", len(r.mail.sent))
	}
}

func TestPlanJobRetriesAFailedSendAndSkipsAFailedRead(t *testing.T) {
	r := newPlanRig()
	ctx := context.Background()
	r.mail.fail = true
	r.accts.fail[r.paused.UserID] = true
	if st, _ := r.job().RunOnce(ctx); st.Failed != 1 || st.Sent != 0 {
		t.Errorf("failing mailer: %+v, want the trial-ending send failed and the unread account not considered", st)
	}
	r.mail.fail = false
	delete(r.accts.fail, r.paused.UserID)
	if st, _ := r.job().RunOnce(ctx); st.Sent != 2 {
		t.Errorf("retry: %+v, want both sent", st)
	}
	r.store.claimFail = true
	if st, _ := r.job().RunOnce(ctx); st.Sent != 0 {
		t.Errorf("claim failing after the sends: %+v", st)
	}
}

// The demo and bypass accounts are never mailed, and an account with no address is not claimed.
func TestPlanJobSkips(t *testing.T) {
	r := newPlanRig()
	r.store.paused = []Recipient{{UserID: r.paused.UserID, Email: "  "}}
	j := r.job()
	j.Skip = map[uuid.UUID]bool{r.trialing.UserID: true}
	if st, _ := j.RunOnce(context.Background()); st.Sent != 0 || len(r.store.claimed) != 0 {
		t.Errorf("%+v %v", st, r.store.claimed)
	}
}

// With the model off the job reads nothing at all: no candidate list, no account.
func TestPlanJobIsInertWithTheModelOff(t *testing.T) {
	r := newPlanRig()
	j := r.job()
	j.Policy = entitlements.Policy{}
	if st, err := j.RunOnce(context.Background()); err != nil || st != (Stats{}) {
		t.Errorf("%+v %v", st, err)
	}
	if r.store.lists != 0 || r.accts.reads != 0 || len(r.mail.sent) != 0 {
		t.Errorf("model off read %d lists and %d accounts, sent %d", r.store.lists, r.accts.reads, len(r.mail.sent))
	}
	// Billing off makes the service's policy the zero value, so the wired job is the same no-op.
	svc := entitlements.New(nil, entitlements.Config{Billing: false, Policy: planPolicy})
	if svc.ModelPolicy().On() {
		t.Error("billing off still reports the model on")
	}
	if entitlements.New(nil, entitlements.Config{Billing: true, Policy: planPolicy}).ModelPolicy().On() {
		t.Error("no database (billing counts as off) still reports the model on")
	}
}

func ptrT(t time.Time) *time.Time { return &t }

// A recipient the provider refuses for good (suppressed or bounced) is final: the claim is kept, nothing is counted as failed (the
// RivoltDatedNoticeFailed series), one WARN names the class, and later runs do not send again. A transient error still retries.
func TestPlanJobRefusedRecipientIsFinalAndNotCountedFailed(t *testing.T) {
	r := newPlanRig()
	ctx := context.Background()
	var outcomes []string
	var logs strings.Builder
	job := func() *PlanJob {
		j := r.job()
		j.Observe = func(kind, outcome string) { outcomes = append(outcomes, kind+"/"+outcome) }
		j.Logger = slog.New(slog.NewTextHandler(&logs, nil))
		return j
	}
	r.mail.err = fmt.Errorf("%w: cloudflare status 400", email.ErrRecipientRefused)
	st, _ := job().RunOnce(ctx)
	if st.Failed != 0 || st.Sent != 0 || len(r.store.refused) != 2 {
		t.Fatalf("refused run: %+v refused=%v, want 0 failed and both accounts marked refused", st, r.store.refused)
	}
	for _, o := range outcomes {
		if strings.HasSuffix(o, "/"+launchnotice.OutcomeFailed) {
			t.Errorf("a refused recipient was observed as failed: %v", outcomes)
		}
	}
	if !strings.Contains(logs.String(), "recipient suppressed, not retried") || !strings.Contains(logs.String(), "user_id=") || !strings.Contains(logs.String(), "kind=") {
		t.Errorf("log lacks the class, kind or user id: %s", logs.String())
	}
	// The mailer recovers: nobody is sent to, because the refusal is final.
	r.mail.err = nil
	if st, _ := job().RunOnce(ctx); st.Sent != 0 || len(r.mail.sent) != 0 {
		t.Errorf("a refused recipient was retried: %+v sent=%d", st, len(r.mail.sent))
	}
}

// A transient error (not ErrRecipientRefused) is still failed and still retried.
func TestPlanJobTransientErrorStillRetries(t *testing.T) {
	r := newPlanRig()
	ctx := context.Background()
	r.mail.err = errors.New("email: cloudflare status 503")
	if st, _ := r.job().RunOnce(ctx); st.Failed != 2 || len(r.store.refused) != 0 {
		t.Fatalf("transient run: %+v refused=%v", st, r.store.refused)
	}
	r.mail.err = nil
	if st, _ := r.job().RunOnce(ctx); st.Sent != 2 {
		t.Errorf("retry after a transient error: %+v, want both sent", st)
	}
}
