package billingmail

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/email"
	"github.com/apohor/rivolt/internal/entitlements"
	"github.com/apohor/rivolt/internal/launchnotice"
)

// The Pro-only model's service emails (docs/PRO_ONLY_MODEL.md, sections 1 and 5): one trial-ending email per account when its trial has
// TrialEndingDays or fewer left, and one paused email per account when its recording pauses. Only an account the model gives a phase to can
// get either: a grandfathered free account, a founding account in its free year and a paying account never match, and nothing is sent
// because the switch was set (a founding account pauses only after its own year and grace). With the model off (RIVOLT_PRO_ONLY_FROM
// unset, or billing off) the job returns before reading anything.
//
// Like the other billing emails they are service emails: they go out with engagement emails off, to a verified address of an account that
// is not disabled, and each is a row in account_notices per (account, kind) that is claimed, sent and marked, so N replicas and restarts
// send it once and a failed send is retried by the next run. The phase is decided in Go by entitlements.Policy over the account's rows (the
// same function as the banners and the recording gate); the SQL only narrows the accounts to look at.

// Kinds of the two emails (account_notices.kind and the metric's kind label).
const (
	KindTrialEnding = launchnotice.KindBillingTrialEnding
	KindPaused      = launchnotice.KindBillingPaused
)

// TrialEndingDays is when the trial-ending email goes out: the trial has this many days or fewer left.
const TrialEndingDays = 7

// PausedRecentFor is how long after recording paused the paused email still goes out. An account paused longer ago (the job was not
// running then) is not told late, as if it were news.
const PausedRecentFor = 7 * 24 * time.Hour

const day = 24 * time.Hour

// TrialEndingDue is whether the account is owed the trial-ending email at now, and what it states: the account is in the model's trial
// phase (so not grandfathered, founding or paying) and its trial ends within TrialEndingDays. rows must include the synthetic trial
// (entitlements.Service.Account does).
func TrialEndingDue(p entitlements.Policy, rows []entitlements.Row, created, now time.Time) (TrialEndingParams, bool) {
	if !p.On() || p.AccessFor(rows, created, now).Phase != entitlements.PhaseTrial {
		return TrialEndingParams{}, false
	}
	end, ok := entitlements.ActiveTrialEnd(rows, now)
	if !ok {
		return TrialEndingParams{}, false // the trial has not started (no truck yet): it has no end to announce
	}
	left := CalendarDaysLeft(end, now)
	if !end.After(now) || left > TrialEndingDays {
		return TrialEndingParams{}, false
	}
	graceEnds := end.Add(p.Grace)
	return TrialEndingParams{
		DaysLeft:  left,
		TrialEnds: end.UTC().Format("2006-01-02"),
		GraceDays: int(p.Grace / day),
		GraceEnds: graceEnds.UTC().Format("2006-01-02"),
	}, true
}

// CalendarDaysLeft is the number of UTC calendar days from now's date to end's date: 0 on the day the trial ends. It is how the web banner
// counts (trialDays in web/src/lib/proCopy.ts), so the email and the banner state the same number on the same day.
func CalendarDaysLeft(end, now time.Time) int {
	e, n := end.UTC(), now.UTC()
	ed := time.Date(e.Year(), e.Month(), e.Day(), 0, 0, 0, 0, time.UTC)
	nd := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)
	return int(ed.Sub(nd).Round(day) / day)
}

// PausedDue is whether the account is owed the paused email at now: the model says paused, and it paused less than PausedRecentFor ago.
// A grandfathered account never pauses, so never gets it; a founding account gets it when its free year and grace have run out (its
// founding-end notice told it first).
func PausedDue(p entitlements.Policy, rows []entitlements.Row, created, now time.Time) (PausedParams, bool) {
	if !p.On() {
		return PausedParams{}, false
	}
	since, ok := p.PausedSince(rows, created, now)
	if !ok || now.Sub(since) > PausedRecentFor {
		return PausedParams{}, false
	}
	return PausedParams{Since: since.UTC().Format("2006-01-02")}, true
}

// Recipient is an account the SQL narrowed to, with its address.
type Recipient struct {
	UserID uuid.UUID
	Email  string
}

// PlanStore is what PlanJob needs from the database, so the selection and the claim are tested on a fake too.
type PlanStore interface {
	// TrialEndingCandidates and PausedCandidates list the accounts that may be owed each email and have not had it, with a verified
	// address. They may list more than are owed (the job decides with the policy); never fewer.
	TrialEndingCandidates(ctx context.Context, p entitlements.Policy, now time.Time) ([]Recipient, error)
	PausedCandidates(ctx context.Context, p entitlements.Policy, now time.Time) ([]Recipient, error)
	// Claim takes the right to send the account's email of this kind and stores what it states: true for exactly one caller until the
	// claim is released or goes stale, and never once the email was sent.
	Claim(ctx context.Context, uid uuid.UUID, kind string, params any, now time.Time) (bool, error)
	MarkSent(ctx context.Context, uid uuid.UUID, kind string) error
	ReleaseClaim(ctx context.Context, uid uuid.UUID, kind string) error
	// MarkRefused ends the retries of a recipient the provider refused for good (suppressed or permanently bounced).
	MarkRefused(ctx context.Context, uid uuid.UUID, kind string) error
}

// Accounts reads an account's rows as the model sees them (entitlements.Service.Account).
type Accounts interface {
	Account(ctx context.Context, uid uuid.UUID) ([]entitlements.Row, time.Time, error)
}

// PlanJob sends the trial-ending and paused emails.
type PlanJob struct {
	Policy   entitlements.Policy // the zero value (off) sends nothing and reads nothing
	Store    PlanStore
	Accounts Accounts
	Mailer   Mailer
	Now      func() time.Time
	Logger   *slog.Logger
	Skip     map[uuid.UUID]bool // the demo and bypass accounts
	Observe  func(kind, outcome string)
}

func (j *PlanJob) log() *slog.Logger {
	if j.Logger != nil {
		return j.Logger
	}
	return slog.Default()
}

func (j *PlanJob) observe(kind, outcome string) {
	if j.Observe != nil {
		j.Observe(kind, outcome)
	}
}

// RunOnce sends what is due. Considered counts the accounts owed an email at this run.
func (j *PlanJob) RunOnce(ctx context.Context) (Stats, error) {
	var st Stats
	if !j.Policy.On() || j.Store == nil || j.Accounts == nil || j.Mailer == nil {
		return st, nil
	}
	now := time.Now()
	if j.Now != nil {
		now = j.Now()
	}
	for _, kind := range []string{KindTrialEnding, KindPaused} {
		list := j.Store.TrialEndingCandidates
		if kind == KindPaused {
			list = j.Store.PausedCandidates
		}
		rs, err := list(ctx, j.Policy, now)
		if err != nil {
			return st, err
		}
		for _, r := range rs {
			if ctx.Err() != nil {
				return st, ctx.Err()
			}
			if j.Skip[r.UserID] || strings.TrimSpace(r.Email) == "" {
				continue
			}
			rows, created, err := j.Accounts.Account(ctx, r.UserID)
			if err != nil {
				// No answer is no email: a failed read must not tell anyone their trial ends or their recording paused.
				j.log().Warn("plan email: account not read; skipped this run", "kind", kind, "user_id", r.UserID.String(), "err", err.Error())
				continue
			}
			var params any
			var due bool
			if kind == KindTrialEnding {
				params, due = TrialEndingDue(j.Policy, rows, created, now)
			} else {
				params, due = PausedDue(j.Policy, rows, created, now)
			}
			if !due {
				continue
			}
			st.Considered++
			j.send(ctx, &st, kind, r, params, now)
		}
	}
	return st, nil
}

func (j *PlanJob) send(ctx context.Context, st *Stats, kind string, r Recipient, params any, now time.Time) {
	raw, err := json.Marshal(params)
	if err != nil {
		st.Failed++
		j.observe(kind, launchnotice.OutcomeFailed)
		return
	}
	subject, text, html, ok := renderPlan(kind, raw)
	if !ok {
		st.Failed++
		j.observe(kind, launchnotice.OutcomeFailed)
		return
	}
	claimed, err := j.Store.Claim(ctx, r.UserID, kind, params, now)
	if err != nil {
		st.Failed++
		j.observe(kind, launchnotice.OutcomeFailed)
		j.log().Warn("plan email: claim failed", "kind", kind, "user_id", r.UserID.String(), "err", err.Error())
		return
	}
	if !claimed {
		st.Skipped++
		j.observe(kind, launchnotice.OutcomeSkipped)
		return
	}
	err = j.Mailer.Send(ctx, email.Message{To: strings.TrimSpace(r.Email), Subject: subject, Text: text, HTML: html, IdempotencyKey: kind + "-" + r.UserID.String()})
	if errors.Is(err, email.ErrRecipientRefused) {
		_ = j.Store.MarkRefused(ctx, r.UserID, kind)
		st.Skipped++
		j.observe(kind, launchnotice.OutcomeRefused)
		j.log().Warn("plan email: recipient suppressed, not retried", "kind", kind, "user_id", r.UserID.String())
		return
	}
	if err != nil {
		_ = j.Store.ReleaseClaim(ctx, r.UserID, kind)
		st.Failed++
		j.observe(kind, launchnotice.OutcomeFailed)
		j.log().Warn("plan email: send failed; will retry", "kind", kind, "user_id", r.UserID.String())
		return
	}
	if err := j.Store.MarkSent(ctx, r.UserID, kind); err != nil {
		j.log().Warn("plan email: sent but not marked", "kind", kind, "user_id", r.UserID.String(), "err", err.Error())
	}
	st.Sent++
	j.observe(kind, launchnotice.OutcomeSent)
}

// ---- Postgres

// PGPlan is PlanStore over the system pool.
type PGPlan struct{ DB *sql.DB }

// notSent is "this account has not had this email" for the users row u; the kind is the query's $2.
const notSent = `NOT EXISTS (SELECT 1 FROM account_notices n WHERE n.user_id = u.id AND n.kind = $2 AND n.email_sent_at IS NOT NULL)`

// TrialEndingCandidates: accounts created at or after the switch whose trial (a real trial row, or the synthetic one that runs the trial
// length from the first real truck) ends within TrialEndingDays.
func (s PGPlan) TrialEndingCandidates(ctx context.Context, p entitlements.Policy, now time.Time) ([]Recipient, error) {
	return s.recipients(ctx, `
		SELECT u.id, btrim(u.email) FROM users u
		 WHERE u.created_at >= $1 AND `+eligibleUser+` AND `+notSent+`
		   AND (EXISTS (SELECT 1 FROM entitlements e WHERE e.user_id = u.id AND e.source = 'trial' AND e.status = 'active'
		                 AND e.current_period_end > $3 AND e.current_period_end <= $4)
		        OR (NOT EXISTS (SELECT 1 FROM entitlements e WHERE e.user_id = u.id AND e.source = 'trial')
		            AND (SELECT min(v.created_at) FROM vehicles v WHERE v.user_id = u.id AND v.rivian_vehicle_id <> ''
		                  AND v.rivian_vehicle_id NOT LIKE 'electrafi-%') + make_interval(secs => $5) BETWEEN $3 AND $4))
		 ORDER BY u.id`,
		p.From, KindTrialEnding, now, now.Add(TrialEndingDays*day), p.Trial.Seconds())
}

// PausedCandidates: accounts the recording gate pauses at now (entitlements.RecordingAllowedSQL, the same condition the lease coordinator
// reads), so a grandfathered account is never listed.
func (s PGPlan) PausedCandidates(ctx context.Context, p entitlements.Policy, now time.Time) ([]Recipient, error) {
	if !p.On() {
		return nil, nil
	}
	return s.recipients(ctx, `
		SELECT u.id, btrim(u.email) FROM users u
		 WHERE `+eligibleUser+` AND `+notSent+`
		   AND NOT `+entitlements.RecordingAllowedSQL(p, "$1::timestamptz", uuid.Nil, "u")+`
		 ORDER BY u.id`,
		now, KindPaused)
}

func (s PGPlan) recipients(ctx context.Context, q string, args ...any) ([]Recipient, error) {
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Recipient
	for rows.Next() {
		var r Recipient
		if err := rows.Scan(&r.UserID, &r.Email); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Claim creates the account's row of this kind or takes the claim on it, in one statement: two replicas racing get one true. The row's
// in-app side is not wanted (the banners show these states), so it is created already expired. While the email is unsent the stored params
// follow what this run states, so a retry never states an old date.
func (s PGPlan) Claim(ctx context.Context, uid uuid.UUID, kind string, params any, now time.Time) (bool, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return false, err
	}
	var one int
	err = s.DB.QueryRowContext(ctx, `
		INSERT INTO account_notices (user_id, kind, params, shows_until, email_claimed_at) VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (user_id, kind) DO UPDATE SET params = EXCLUDED.params, email_claimed_at = now()
		 WHERE account_notices.email_sent_at IS NULL
		   AND (account_notices.email_claimed_at IS NULL OR account_notices.email_claimed_at < now() - make_interval(secs => $5))
		RETURNING 1`, uid, kind, raw, now, launchnotice.ClaimStale.Seconds()).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s PGPlan) MarkSent(ctx context.Context, uid uuid.UUID, kind string) error {
	return launchnotice.Store{DB: s.DB}.MarkSent(ctx, uid, kind)
}

func (s PGPlan) MarkRefused(ctx context.Context, uid uuid.UUID, kind string) error {
	return launchnotice.Store{DB: s.DB}.MarkRefused(ctx, uid, kind)
}

func (s PGPlan) ReleaseClaim(ctx context.Context, uid uuid.UUID, kind string) error {
	return launchnotice.Store{DB: s.DB}.ReleaseClaim(ctx, uid, kind)
}
