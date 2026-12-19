package launchnotice

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/email"
)

type fakeDated struct {
	cands    []FoundingCandidate
	prep     map[uuid.UUID]Prepared
	sent     map[uuid.UUID]bool
	released []uuid.UUID
	refused  []uuid.UUID
}

func (f *fakeDated) FoundingCandidates(context.Context, time.Time) ([]FoundingCandidate, error) {
	var out []FoundingCandidate
	for _, c := range f.cands {
		if !f.sent[c.UserID] {
			out = append(out, c)
		}
	}
	return out, nil
}
func (f *fakeDated) PrepareFounding(_ context.Context, c FoundingCandidate, _ time.Time, wantEmail bool) (Prepared, error) {
	p := f.prep[c.UserID]
	p.Claimed = p.Claimed && wantEmail
	return p, nil
}
func (f *fakeDated) MarkSent(_ context.Context, uid uuid.UUID, _ string) error {
	f.sent[uid] = true
	return nil
}
func (f *fakeDated) ReleaseClaim(_ context.Context, uid uuid.UUID, _ string) error {
	f.released = append(f.released, uid)
	return nil
}

func (f *fakeDated) MarkRefused(_ context.Context, uid uuid.UUID, _ string) error {
	f.refused = append(f.refused, uid)
	return nil
}

type recMail struct {
	msgs []email.Message
	fail bool
	err  error
}

func (m *recMail) Send(_ context.Context, msg email.Message) error {
	if m.err != nil {
		return m.err
	}
	if m.fail {
		return errors.New("boom")
	}
	m.msgs = append(m.msgs, msg)
	return nil
}

var (
	idA = uuid.MustParse("00000000-0000-4000-8000-0000000000a1")
	idB = uuid.MustParse("00000000-0000-4000-8000-0000000000b2")
	idC = uuid.MustParse("00000000-0000-4000-8000-0000000000c3")
	idD = uuid.MustParse("00000000-0000-4000-8000-0000000000d4")
)

func datedJob(f *fakeDated, m *recMail) (*DatedJob, *[]string) {
	var seen []string
	return &DatedJob{Store: f, Mailer: m, Now: func() time.Time { return day("2027-10-01") }, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Observe: func(kind, outcome string) { seen = append(seen, kind+"/"+outcome) }}, &seen
}

func TestFoundingNoticeSendsOncePerAccount(t *testing.T) {
	f := &fakeDated{
		cands: []FoundingCandidate{
			{UserID: idA, Email: "a@example.test", Verified: true, End: day("2027-11-15")},
			{UserID: idB, Email: "b@example.test", Verified: true, End: day("2027-11-15"), Subscribed: true},
			{UserID: idC, Email: "c@example.test", Verified: false, End: day("2027-11-15")},
		},
		prep: map[uuid.UUID]Prepared{
			idA: {Params: FoundingParams{End: "2027-11-15"}, Claimed: true},
			idB: {Params: FoundingParams{End: "2027-11-15", Subscribed: true}, Claimed: true},
			idC: {Params: FoundingParams{End: "2027-11-15"}},
		},
		sent: map[uuid.UUID]bool{},
	}
	m := &recMail{}
	j, seen := datedJob(f, m)
	st, err := j.RunOnce(context.Background())
	if err != nil || st.Sent != 2 || st.InApp != 3 || st.Late != 0 {
		t.Fatalf("%+v %v", st, err)
	}
	if len(m.msgs) != 2 || m.msgs[0].Subject != "Your free year of Rivolt Pro ends on November 15, 2027" || m.msgs[1].Subject != "Your free year of Rivolt Pro ends on November 15, 2027; your subscription continues" {
		t.Fatalf("emails: %+v", m.msgs)
	}
	if strings.Contains(m.msgs[0].Text, "subscription continues") || !strings.Contains(m.msgs[1].Text, "Your Rivolt Pro subscription continues from that day, so nothing changes for you") {
		t.Errorf("the subscriber variant is wrong:\n%s\n---\n%s", m.msgs[0].Text, m.msgs[1].Text)
	}
	if !strings.HasPrefix(m.msgs[0].IdempotencyKey, "founding-end-") || strings.Contains(m.msgs[0].Text, "FOUNDING_END_DATE") {
		t.Errorf("key %q / placeholder", m.msgs[0].IdempotencyKey)
	}
	// Unverified: in-app only. A second run finds nothing to send.
	for _, msg := range m.msgs {
		if msg.To == "c@example.test" {
			t.Error("an unverified address got an email")
		}
	}
	if st, _ := j.RunOnce(context.Background()); st.Sent != 0 || len(m.msgs) != 2 {
		t.Errorf("second run sent more: %+v, %d emails", st, len(m.msgs))
	}
	if len(*seen) == 0 {
		t.Error("no outcomes counted")
	}
}

func TestLateFoundingNoticeIsExtendedAndCounted(t *testing.T) {
	f := &fakeDated{
		cands: []FoundingCandidate{{UserID: idA, Email: "a@example.test", Verified: true, End: day("2027-10-20")}},
		prep: map[uuid.UUID]Prepared{idA: {Params: FoundingParams{End: "2027-10-31", ExtendedFrom: "2027-10-20"}, Claimed: true, Extended: true,
			Shortfall: 11 * 24 * time.Hour}},
		sent: map[uuid.UUID]bool{},
	}
	m := &recMail{}
	var extended []uuid.UUID
	j, seen := datedJob(f, m)
	j.OnExtend = func(uid uuid.UUID) { extended = append(extended, uid) }
	st, err := j.RunOnce(context.Background())
	if err != nil || st.Late != 1 || st.WorstShortfall != 11*24*time.Hour || st.Sent != 1 {
		t.Fatalf("%+v %v", st, err)
	}
	if len(extended) != 1 || extended[0] != idA {
		t.Errorf("the plan cache was not invalidated: %v", extended)
	}
	body := m.msgs[0].Text
	if !strings.Contains(body, "ends on October 31, 2027") || !strings.Contains(body, "We moved this date from October 20, 2027 to October 31, 2027 so that you have at least 30 days' notice.") {
		t.Errorf("the email does not state the extended date:\n%s", body)
	}
	found := false
	for _, s := range *seen {
		if s == "founding_end/late" {
			found = true
		}
	}
	if !found {
		t.Errorf("the late case was not counted: %v", *seen)
	}
}

func TestFoundingNoticeFailureReleasesTheClaim(t *testing.T) {
	f := &fakeDated{
		cands: []FoundingCandidate{{UserID: idA, Email: "a@example.test", Verified: true, End: day("2027-11-15")}},
		prep:  map[uuid.UUID]Prepared{idA: {Params: FoundingParams{End: "2027-11-15"}, Claimed: true}},
		sent:  map[uuid.UUID]bool{},
	}
	j, _ := datedJob(f, &recMail{fail: true})
	st, err := j.RunOnce(context.Background())
	if err != nil || st.Failed != 1 || st.Sent != 0 || len(f.released) != 1 || f.sent[idA] {
		t.Errorf("%+v %v released=%v sent=%v", st, err, f.released, f.sent)
	}
}

func TestFoundingNoticeSkipsExcludedAccounts(t *testing.T) {
	f := &fakeDated{cands: []FoundingCandidate{{UserID: idD, Email: "d@example.test", Verified: true, End: day("2027-11-15")}},
		prep: map[uuid.UUID]Prepared{idD: {Params: FoundingParams{End: "2027-11-15"}, Claimed: true}}, sent: map[uuid.UUID]bool{}}
	m := &recMail{}
	j, _ := datedJob(f, m)
	j.Skip = map[uuid.UUID]bool{idD: true}
	if st, _ := j.RunOnce(context.Background()); st.Considered != 0 || len(m.msgs) != 0 {
		t.Errorf("an excluded account was noticed: %+v", st)
	}
}

func TestFoundingCopy(t *testing.T) {
	p := FoundingParams{End: "2027-11-15"}
	if tok := Unfilled(RenderFoundingEmail(p) + FoundingSubject(p)); tok != "" {
		t.Errorf("leftover %q", tok)
	}
	for _, want := range []string{"November 15, 2027", "the full export", "not affiliated with Rivian", "Nothing is charged and nothing is deleted"} {
		if !strings.Contains(RenderFoundingEmail(p), want) {
			t.Errorf("missing %q", want)
		}
	}
	in := RenderFoundingInApp(FoundingParams{End: "2027-11-15", Subscribed: true, ExtendedFrom: "2027-11-01"})
	if !strings.Contains(in.Body, "subscription continues") || !strings.Contains(in.Body, "moved the date from November 1, 2027") || !strings.Contains(in.Title, "November 15, 2027") {
		t.Errorf("%+v", in)
	}
}

// Both variants carry the Plan card and export links and the billing emails' footer.
func TestFoundingEmailsCarryTheLinksAndTheFooter(t *testing.T) {
	for name, p := range map[string]FoundingParams{
		"free":       {End: "2027-11-15"},
		"free ext":   {End: "2027-11-15", ExtendedFrom: "2027-11-01"},
		"subscribed": {End: "2027-11-15", Subscribed: true, NextCharge: "2027-12-03"},
		"sub no end": {End: "2027-11-15", Subscribed: true},
	} {
		body := RenderFoundingEmail(p)
		for _, want := range []string{
			"https://rivolt.dev/settings#plan", "https://rivolt.dev/settings#export",
			"Terms: https://rivolt.dev/terms · Privacy: https://rivolt.dev/privacy", "support@rivolt.dev", "not affiliated with Rivian",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: missing %q", name, want)
			}
		}
		if tok := Unfilled(body + FoundingSubject(p)); tok != "" {
			t.Errorf("%s: leftover %q", name, tok)
		}
	}
}

// Plain-text mail is one line per paragraph; the client wraps it. No hard wraps inside the long paragraphs.
func TestFoundingEmailHasNoHardWrapsInsideParagraphs(t *testing.T) {
	body := RenderFoundingEmail(FoundingParams{End: "2027-11-15"})
	for _, start := range []string{"What changes on that date", "What does not change", "To keep Pro"} {
		i := strings.Index(body, start)
		if i < 0 {
			t.Fatalf("no paragraph starting %q", start)
		}
		para := body[i:]
		if j := strings.Index(para, "\n\n"); j >= 0 {
			para = para[:j]
		}
		// "To keep Pro" is followed by the "Or do nothing" line on purpose (offer, then the alternative); the others are one line.
		if start != "To keep Pro" && strings.Contains(strings.TrimRight(para, "\n"), "\n") {
			t.Errorf("%q paragraph is wrapped: %q", start, para)
		}
	}
	if strings.Contains(body, "Settings -> ") {
		t.Error("the email still points at Settings -> ... in prose instead of links")
	}
}

// A subscriber whose subscription outlasts the founding year gets the short note: no list of losses, no prices, no offer.
func TestSubscribedFoundingEmailIsShortAndMakesNoOffer(t *testing.T) {
	p := FoundingParams{End: "2027-11-15", Subscribed: true, NextCharge: "2027-12-03"}
	body := RenderFoundingEmail(p)
	for _, want := range []string{"Your free founding year of Rivolt Pro ends on November 15, 2027", "nothing changes for you", "your next charge is on December 3, 2027"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, banned := range []string{"What changes", "What does not change", "at no charge", "$3.99", "$34.99", "Or do nothing", "Activity, Money and Truck"} {
		if strings.Contains(body, banned) {
			t.Errorf("the subscribed email says %q", banned)
		}
	}
	if !strings.Contains(FoundingSubject(p), "your subscription continues") {
		t.Errorf("subject %q", FoundingSubject(p))
	}
	// Without a charge date it still reads whole.
	if b := RenderFoundingEmail(FoundingParams{End: "2027-11-15", Subscribed: true}); strings.Contains(b, "next charge") || !strings.Contains(b, "Pro stays on.") {
		t.Errorf("no-date variant: %q", b)
	}
	// An extended year still says so.
	if b := RenderFoundingEmail(FoundingParams{End: "2027-11-15", ExtendedFrom: "2027-11-01", Subscribed: true}); !strings.Contains(b, "We moved this date from November 1, 2027 to November 15, 2027") {
		t.Errorf("extended: %q", b)
	}
}

// The free variant keeps the opening and the three paragraphs of what changes, what does not, and how to keep Pro.
func TestFreeFoundingEmailKeepsItsBody(t *testing.T) {
	body := RenderFoundingEmail(FoundingParams{End: "2027-11-15"})
	for _, want := range []string{"Your account has had Rivolt Pro at no charge", "What changes on that date", "What does not change", "$3.99 a month or $34.99 a year", "Or do nothing: recording pauses after the grace period, and nothing is deleted either way."} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if FoundingSubject(FoundingParams{End: "2027-11-15"}) != "Your free year of Rivolt Pro ends on November 15, 2027" {
		t.Error("the free subject changed")
	}
}

// The free variant states the Pro-only rules at the founding end: no second trial, a 7-day grace period, then recording pauses until the
// account subscribes; nothing is deleted and the export stays free. It promises no free tier, in the email or in the app.
func TestFreeFoundingNoticeStatesGraceThenPause(t *testing.T) {
	for name, p := range map[string]FoundingParams{"free": {End: "2027-11-15"}, "free ext": {End: "2027-11-15", ExtendedFrom: "2027-11-01"}} {
		body := RenderFoundingEmail(p)
		for _, want := range []string{"without a second trial", "a 7-day grace period, then recording of your truck pauses until you subscribe", "nothing is deleted", "the full export of everything stays free", "recording resumes"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s email: missing %q", name, want)
			}
		}
		in := RenderFoundingInApp(p)
		for _, want := range []string{"November 15, 2027", "7-day grace period", "recording pauses until you subscribe from the Plan card", "nothing is deleted", "the full export stays free"} {
			if !strings.Contains(in.Body+in.Title, want) {
				t.Errorf("%s in-app: missing %q in %q", name, want, in.Body)
			}
		}
		for _, text := range []string{body, in.Body, in.Title, RenderFoundingEmailHTML(p)} {
			if l := strings.ToLower(text); strings.Contains(l, "free tier") || strings.Contains(l, "free window") || strings.Contains(l, "history window") {
				t.Errorf("%s: promises a free tier: %q", name, text)
			}
		}
	}
}

func TestFoundingInAppLinksFollowTheVariant(t *testing.T) {
	free := RenderFoundingInApp(FoundingParams{End: "2027-11-15"})
	sub := RenderFoundingInApp(FoundingParams{End: "2027-11-15", Subscribed: true, NextCharge: "2027-12-03"})
	hrefs := func(in InApp) string {
		var out []string
		for _, l := range in.Links {
			out = append(out, l.Href)
		}
		return strings.Join(out, " ")
	}
	if !strings.Contains(hrefs(free), "/support#free-and-pro") || !strings.Contains(hrefs(free), "/settings#plan") || !strings.Contains(hrefs(free), "/settings#export") {
		t.Errorf("free links: %s", hrefs(free))
	}
	if strings.Contains(hrefs(sub), "free-and-pro") || !strings.Contains(hrefs(sub), "/settings#plan") {
		t.Errorf("subscribed links: %s", hrefs(sub))
	}
	if !strings.Contains(sub.Body, "next charge on December 3, 2027") {
		t.Errorf("subscribed body: %q", sub.Body)
	}
}

// ---- renewal reminder (a stub until the billing item wires a source)

func TestRenewalJobWithoutASourceSendsNothing(t *testing.T) {
	st, err := (&RenewalJob{}).RunOnce(context.Background())
	if err != nil || st != (DatedStats{}) {
		t.Errorf("%+v %v", st, err)
	}
}

func TestRenewalKindIsPerPeriod(t *testing.T) {
	if RenewalKind(day("2027-12-01")) == RenewalKind(day("2028-12-01")) || RenewalKind(day("2027-12-01")) != "renewal_20271201" {
		t.Error("the reminder is not one per renewal period")
	}
}

func TestRenewalReminderCopy(t *testing.T) {
	p := RenewalParams{RenewsOn: "2027-12-01", PriceLabel: "$34.99 a year"}
	body := RenderRenewalEmail(p)
	for _, want := range []string{"December 1, 2027", "$34.99 a year", PlanURL, "nothing is deleted"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if !strings.Contains(RenewalSubject(p), "December 1, 2027") {
		t.Error(RenewalSubject(p))
	}
}

// The reminder links to the Plan card in Settings, never to a billing-portal session: those expire and are a bearer link if the email is forwarded.
func TestRenewalReminderLinksToThePlanCard(t *testing.T) {
	body := RenderRenewalEmail(RenewalParams{RenewsOn: "2027-12-01", PriceLabel: "$34.99 a year"})
	if !strings.Contains(body, "https://rivolt.dev/settings#plan") || strings.Contains(body, "stripe.com") {
		t.Errorf("cancel link:\n%s", body)
	}
}

// A refused recipient (suppressed or bounced) ends the retries and is not a "failed" outcome.
func TestFoundingNoticeRefusedRecipientIsFinal(t *testing.T) {
	f := &fakeDated{
		cands: []FoundingCandidate{{UserID: idA, Email: "a@example.test", Verified: true, End: day("2027-11-15")}},
		prep:  map[uuid.UUID]Prepared{idA: {Params: FoundingParams{End: "2027-11-15"}, Claimed: true}},
		sent:  map[uuid.UUID]bool{},
	}
	j, seen := datedJob(f, &recMail{err: email.ErrRecipientRefused})
	st, err := j.RunOnce(context.Background())
	if err != nil || st.Failed != 0 || st.Sent != 0 || len(f.refused) != 1 || len(f.released) != 0 || f.sent[idA] {
		t.Errorf("%+v %v refused=%v released=%v sent=%v", st, err, f.refused, f.released, f.sent)
	}
	for _, o := range *seen {
		if o == KindFoundingEnd+"/"+OutcomeFailed {
			t.Errorf("observed failed: %v", *seen)
		}
	}
}
