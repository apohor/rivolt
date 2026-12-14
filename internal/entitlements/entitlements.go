// Package entitlements answers "is this account Pro, and why": the rules of Rivolt Pro's plan, in one place.
//
// Rows (table entitlements, one per account and source) say what grants Pro; Compute turns them into a State at a moment in time. Service
// reads them (cached briefly) and adds the two cases that need no row: billing off (every self-hosted install; everyone is Pro and the
// table is never read) and the demo account (the showroom is always Pro). Nothing here writes: the rows are written by the billing webhooks,
// the sign-up trial, the launch-day founding grant and operator grants, each in its own item. Nothing here touches Rivian: the plan is
// tier-blind to the poller and the shared budget.
package entitlements

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/histwin"
)

// Sources a Pro grant can come from, plus the two that need no row.
const (
	SourceApple      = "apple"
	SourceStripe     = "stripe"
	SourceTrial      = "trial"
	SourceFounding   = "founding"
	SourceGrant      = "grant"
	SourceBillingOff = "billing_off" // billing is off on this install: everyone is Pro
	SourceDemo       = "demo"        // the demo account is the showroom
)

// Statuses of a row.
const (
	StatusActive  = "active"
	StatusPastDue = "past_due"
	StatusEnded   = "ended"
)

// Grace is how long a paid subscription whose renewal failed stays Pro after its period end.
const Grace = 7 * 24 * time.Hour

// Row is one entitlement row.
type Row struct {
	Source    string
	Status    string
	PeriodEnd *time.Time // nil: no end
	// CancelAtPeriodEnd is a paid subscription set to not renew: still Pro until PeriodEnd (plan_cancels_at).
	CancelAtPeriodEnd bool
	// UpdatedAt is when the row last changed; it dates an ended row that has no period end (a refund, a revoke).
	UpdatedAt time.Time
}

// State is the plan of one account at one moment.
type State struct {
	Pro bool
	// Source is what makes the account Pro: the strongest granting row (a paid one, then founding, grant, trial), billing_off or demo.
	// Empty when free.
	Source string
	// PeriodEnd is when that grant ends, grace included; nil when free or when it has no end.
	PeriodEnd *time.Time
	// TrialEnds is the trial's end, only while the trial is what grants Pro; nil otherwise.
	TrialEnds *time.Time
	// CancelsAt is when a paid subscription that is set to not renew stops granting Pro (its period end): "cancelled, paid until ...".
	// Only for an active stripe or apple row that is the one granting; nil otherwise.
	CancelsAt *time.Time
	// GraceEnds is when the grace of a paid subscription whose renewal failed runs out: "payment failed, update your card by ...".
	// Only while the row granting Pro is a past-due paid one (stripe or apple); nil otherwise.
	GraceEnds *time.Time
	// EndedAt and EndedSource describe a LAPSE: for a free account that once had Pro, when the most recent grant stopped and which source
	// it was ("Your Pro ended on ..."). Nil/empty for an account that never had Pro, and always for a Pro account.
	EndedAt     *time.Time
	EndedSource string
	// Phase is the account's phase under the Pro-only model (Policy; the Phase* constants), empty while the model is off. Set by Service.State.
	Phase string
	// TrialGraceEnds is when the grace after a trial, founding year, grant or subscription runs out, only in PhaseGrace (the account is Pro
	// until then; Source is then the row the grace follows).
	TrialGraceEnds *time.Time
}

// rank orders the sources a client is told about when several grant Pro.
func rank(source string) int {
	switch source {
	case SourceStripe, SourceApple:
		return 4
	case SourceFounding:
		return 3
	case SourceGrant:
		return 2
	case SourceTrial:
		return 1
	}
	return 0
}

// grantEnd is when a row stops granting Pro, and whether it grants at all right now. An ended row never grants; an active one
// grants until its period end (for ever without one); a past-due paid one for Grace after it.
func grantEnd(r Row, now time.Time) (end *time.Time, grants bool) {
	switch r.Status {
	case StatusActive:
		if r.PeriodEnd == nil {
			return nil, true
		}
		return r.PeriodEnd, now.Before(*r.PeriodEnd)
	case StatusPastDue:
		if r.PeriodEnd == nil {
			return nil, false // a past-due row without an end is malformed: grant nothing
		}
		e := r.PeriodEnd.Add(Grace)
		return &e, now.Before(e)
	}
	return nil, false
}

// Compute is the plan from the rows at now. Several rows may grant at once (a trial and a subscription); the strongest source is
// reported, with its own end, and a client counting down a trial sees TrialEnds only while the trial is what grants.
func Compute(rows []Row, now time.Time) State {
	var best *Row
	var bestEnd *time.Time
	for i := range rows {
		end, ok := grantEnd(rows[i], now)
		if !ok {
			continue
		}
		if best == nil || rank(rows[i].Source) > rank(best.Source) ||
			(rank(rows[i].Source) == rank(best.Source) && later(end, bestEnd)) {
			best, bestEnd = &rows[i], end
		}
	}
	if best == nil {
		return State{EndedAt: lastEnded(rows, now), EndedSource: lastEndedSource(rows, now)}
	}
	st := State{Pro: true, Source: best.Source, PeriodEnd: bestEnd}
	if best.Source == SourceStripe || best.Source == SourceApple {
		switch {
		case best.Status == StatusPastDue:
			st.GraceEnds = bestEnd
		case best.Status == StatusActive && best.CancelAtPeriodEnd && bestEnd != nil:
			st.CancelsAt = bestEnd
		}
	}
	if best.Source == SourceTrial {
		st.TrialEnds = bestEnd
	}
	return st
}

// stoppedAt is when a row stopped granting Pro, if it has: a row past its end (grace included), or an ended row at the earlier of its period
// end and when it was last updated (a refunded or revoked subscription stopped when it was ended, not later when its unused period runs
// out: reading it there would start a second grace). Nil for a row that still grants or never could.
func stoppedAt(r Row, now time.Time) *time.Time {
	switch r.Status {
	case StatusActive:
		if r.PeriodEnd != nil && !now.Before(*r.PeriodEnd) {
			return r.PeriodEnd
		}
	case StatusPastDue:
		if r.PeriodEnd != nil {
			if e := r.PeriodEnd.Add(Grace); !now.Before(e) {
				return &e
			}
		}
	case StatusEnded:
		if !r.UpdatedAt.IsZero() {
			u := r.UpdatedAt
			if r.PeriodEnd != nil && r.PeriodEnd.Before(u) {
				u = *r.PeriodEnd
			}
			return &u
		}
		if r.PeriodEnd != nil && !now.Before(*r.PeriodEnd) {
			return r.PeriodEnd
		}
	}
	return nil
}

// lastEndedRow is the row that stopped most recently.
func lastEndedRow(rows []Row, now time.Time) (*Row, *time.Time) {
	var best *Row
	var bestAt *time.Time
	for i := range rows {
		if at := stoppedAt(rows[i], now); at != nil && (bestAt == nil || at.After(*bestAt)) {
			best, bestAt = &rows[i], at
		}
	}
	return best, bestAt
}

func lastEnded(rows []Row, now time.Time) *time.Time { _, at := lastEndedRow(rows, now); return at }

func lastEndedSource(rows []Row, now time.Time) string {
	if r, _ := lastEndedRow(rows, now); r != nil {
		return r.Source
	}
	return ""
}

// ActiveTrialEnd is the end of a running trial, whatever else the account has: a Stripe subscription bought during the trial starts
// billing at that moment (Stripe's trial_end), so the checkout asks for it here rather than from the display fields.
func ActiveTrialEnd(rows []Row, now time.Time) (time.Time, bool) {
	for _, r := range rows {
		if r.Source == SourceTrial && r.Status == StatusActive && r.PeriodEnd != nil && now.Before(*r.PeriodEnd) {
			return *r.PeriodEnd, true
		}
	}
	return time.Time{}, false
}

// ActiveFreeEnd is the end of the account's free Pro: the latest end among its running founding, grant and trial rows (false: none is running). A new account has none: nothing starts a trial any more, and the 'trial' source is only read, for rows that already exist.
// A subscription bought while one of them runs must start billing when it ends, not at once (that would bill twice for the same months).
func ActiveFreeEnd(rows []Row, now time.Time) (time.Time, bool) {
	var best time.Time
	for _, r := range rows {
		if (r.Source == SourceTrial || r.Source == SourceFounding || r.Source == SourceGrant) && r.Status == StatusActive && r.PeriodEnd != nil && now.Before(*r.PeriodEnd) && r.PeriodEnd.After(best) {
			best = *r.PeriodEnd
		}
	}
	return best, !best.IsZero()
}

// later reports whether a ends after b, where nil means never.
func later(a, b *time.Time) bool {
	switch {
	case b == nil:
		return false
	case a == nil:
		return true
	}
	return a.After(*b)
}

// Service reads plans. The zero value is not usable; use New.
type Service struct {
	db       *sql.DB
	billing  bool
	demo     uuid.UUID
	ttl      time.Duration
	now      func() time.Time
	log      *slog.Logger
	onErr    func()
	mu       sync.Mutex
	cache    map[uuid.UUID]cached
	maxCache int
	// stripeManage is set when Stripe is configured (Config.StripeManage): only then does a billing-off server look at the rows to tell
	// which accounts still hold a Stripe subscription.
	stripeManage atomic.Bool
	// plannerFrom is RIVOLT_PLANNER_PRO_FROM: trip planning is Pro for an account created at or after it. Zero: planning is not gated.
	plannerFrom time.Time
	// policy is the Pro-only model (RIVOLT_PRO_ONLY_FROM and the trial and grace lengths). The zero value is off.
	policy Policy
}

type cached struct {
	st      Rowset
	created time.Time // users.created_at; zero when it could not be read (the history window then treats the account as an existing one)
	at      time.Time
}

// Rowset is the cached form: the rows, so a cache hit is recomputed at the current moment (a trial ending is seen on time).
type Rowset []Row

// Config for New.
type Config struct {
	// Billing is RIVOLT_BILLING: false (the default, every self-hosted install) makes every account Pro without reading the table.
	// Without a database there is nothing to read, so billing counts as off.
	Billing bool
	// Demo is the demo account's id (always Pro with billing on); uuid.Nil for none.
	Demo uuid.UUID
	// TTL is how long an account's rows are cached; 0 means DefaultTTL. A grant written on another replica is seen within it.
	TTL time.Duration
	// PlannerProFrom makes trip planning Pro for accounts created at or after it (RIVOLT_PLANNER_PRO_FROM); an account created before it keeps
	// the free single-day planner and 3 saved trips. The zero value is no gate.
	PlannerProFrom time.Time
	// Policy is the Pro-only model's settings (ParsePolicy); the zero value is off and changes nothing.
	Policy Policy
	Log    *slog.Logger
	// StripeManage is true when Stripe is configured: only then does a billing-off server look at the rows to tell which accounts still
	// hold a Stripe subscription (ManageSubscription). Every self-hosted install that sells nothing leaves it false and reads no row.
	StripeManage bool
	// OnLookupError is told each time the rows could not be read (the metric beside the fail-open warning).
	OnLookupError func()
}

// DefaultTTL bounds how stale a replica's view of an account's rows can be until cross-replica invalidation exists.
const DefaultTTL = 15 * time.Second

// New builds a Service over db (the pool the rows are read with).
func New(db *sql.DB, cfg Config) *Service {
	s := &Service{db: db, billing: cfg.Billing && db != nil, demo: cfg.Demo, ttl: cfg.TTL, now: time.Now, log: cfg.Log, onErr: cfg.OnLookupError,
		cache: map[uuid.UUID]cached{}, maxCache: 4096}
	s.stripeManage.Store(cfg.StripeManage)
	s.plannerFrom = cfg.PlannerProFrom.UTC()
	s.policy = cfg.Policy
	if s.ttl <= 0 {
		s.ttl = DefaultTTL
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	return s
}

// PlannerProFromEnv names the setting that holds the planner cutoff (RFC 3339); unset means trip planning is not gated.
const PlannerProFromEnv = "RIVOLT_PLANNER_PRO_FROM"

// ParsePlannerProFrom reads PlannerProFromEnv's value: empty is no gate (the zero time); anything else must be an RFC 3339 time.
func ParsePlannerProFrom(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: %q is not an RFC 3339 time", PlannerProFromEnv, raw)
	}
	return at.UTC(), nil
}

// Billing reports whether billing is on; clients hide every paywall control when it is not.
func (s *Service) Billing() bool { return s != nil && s.billing }

// State is the account's plan now. The error is the lookup's: callers decide what an unknown plan means (Pro below fails open).
func (s *Service) State(ctx context.Context, uid uuid.UUID) (State, error) {
	if s == nil || !s.billing {
		return State{Pro: true, Source: SourceBillingOff}, nil
	}
	if s.demo != uuid.Nil && uid == s.demo {
		return State{Pro: true, Source: SourceDemo}, nil
	}
	rows, created, err := s.load(ctx, uid)
	if err != nil {
		s.lookupFailed(err)
		return State{}, err
	}
	st := Compute(rows, s.now())
	if s.policy.On() {
		// Grace keeps Pro: Compute is a pure function of the rows (it also feeds TrialEnds, FreeUntil and Stripe's trial_end), so the grace is
		// applied here, once, and every gate reads it through Pro.
		acc := s.policy.AccessFor(rows, created, s.now())
		st.Phase = acc.Phase
		if acc.Phase == PhaseGrace {
			st.Pro, st.Source, st.PeriodEnd, st.TrialGraceEnds = true, acc.GraceSource, acc.GraceEnds, acc.GraceEnds
			st.EndedAt, st.EndedSource = nil, ""
		}
	}
	return st, nil
}

// Pro is whether the account is Pro now. It fails OPEN: if the rows cannot be read, the account counts as Pro, because the cost of that
// is a free account briefly seeing more, while failing closed would hide a paying user's own history. The failure is logged.
func (s *Service) Pro(ctx context.Context, uid uuid.UUID) bool {
	st, err := s.State(ctx, uid)
	if err != nil {
		return true // State has already logged and counted the failure
	}
	return st.Pro
}

// lookupFailed logs and counts a failed read of the rows (rivolt_entitlements_lookup_errors_total): a sustained failure shows as a rate.
func (s *Service) lookupFailed(err error) {
	s.log.Warn("entitlements: lookup failed; an account is treated as Pro where the answer is needed", "err", err.Error())
	if s.onErr != nil {
		s.onErr()
	}
}

// Window is the history window that applies to the account now: the free plan's, or none for a Pro account, billing off, the demo
// account, and (failing open, like Pro) an account whose rows could not be read.
func (s *Service) Window(ctx context.Context, uid uuid.UUID) (histwin.W, bool) {
	if s.Pro(ctx, uid) {
		return histwin.W{}, false
	}
	_, created := s.account(ctx, uid)
	return histwin.Free(s.now(), created), true
}

// PlannerOpen is whether the account may use the trip planner: Pro (which is every account with billing off, the demo and a failed
// lookup), any account while no cutoff is set, and an account created before the cutoff (or whose creation time is unknown), which keeps the
// free single-day planner. False only for a free account created at or after PlannerProFrom.
func (s *Service) PlannerOpen(ctx context.Context, uid uuid.UUID) bool {
	if s == nil || s.plannerFrom.IsZero() || s.Pro(ctx, uid) {
		return true
	}
	_, created := s.account(ctx, uid)
	return created.IsZero() || created.Before(s.plannerFrom)
}

// Created is when the account was created (zero if unknown). The history window's length depends on it (against the cutoff).
func (s *Service) Created(ctx context.Context, uid uuid.UUID) time.Time {
	if s == nil || !s.billing || (s.demo != uuid.Nil && uid == s.demo) {
		return time.Time{}
	}
	_, created := s.account(ctx, uid)
	return created
}

// TrialEnd is the end of the account's running trial (false: none). Billing off, the demo account and a failed lookup have none.
func (s *Service) TrialEnd(ctx context.Context, uid uuid.UUID) (time.Time, bool, error) {
	if s == nil || !s.billing || (s.demo != uuid.Nil && uid == s.demo) {
		return time.Time{}, false, nil
	}
	rows, err := s.rows(ctx, uid)
	if err != nil {
		return time.Time{}, false, err
	}
	end, ok := ActiveTrialEnd(rows, s.now())
	return end, ok, nil
}

// FreeUntil is the end of the account's running free Pro, a trial or the founding year (false: none). Billing off, the demo account and a
// failed lookup have none.
func (s *Service) FreeUntil(ctx context.Context, uid uuid.UUID) (time.Time, bool, error) {
	if s == nil || !s.billing || (s.demo != uuid.Nil && uid == s.demo) {
		return time.Time{}, false, nil
	}
	rows, err := s.rows(ctx, uid)
	if err != nil {
		return time.Time{}, false, err
	}
	end, ok := ActiveFreeEnd(rows, s.now())
	return end, ok, nil
}

// ModelPolicy is the Pro-only model's settings as they apply on this install: the zero Policy (off) when billing is off, because then no
// account has a phase.
func (s *Service) ModelPolicy() Policy {
	if s == nil || !s.billing {
		return Policy{}
	}
	return s.policy
}

// Account is the account's rows as the model reads them (the synthetic trial included) and its creation time, from the same cache as State.
// The error is the lookup's; there is no fail-open answer here, so a caller that sends something on the result skips the account instead.
func (s *Service) Account(ctx context.Context, uid uuid.UUID) ([]Row, time.Time, error) {
	if s == nil || !s.billing {
		return nil, time.Time{}, errors.New("entitlements: billing is off")
	}
	rows, created, err := s.load(ctx, uid)
	return rows, created, err
}

// Invalidate drops the cached rows of one account on this replica (call it after writing one).
func (s *Service) Invalidate(uid uuid.UUID) {
	if s == nil {
		return
	}
	s.mu.Lock()
	delete(s.cache, uid)
	s.mu.Unlock()
}

func (s *Service) rows(ctx context.Context, uid uuid.UUID) (Rowset, error) {
	out, _, err := s.load(ctx, uid)
	return out, err
}

// account is the account's creation time from the same cache entry as its rows; a failed read is logged and gives the zero time.
func (s *Service) account(ctx context.Context, uid uuid.UUID) (Rowset, time.Time) {
	out, created, err := s.load(ctx, uid)
	if err != nil {
		s.lookupFailed(err)
	}
	return out, created
}

func (s *Service) load(ctx context.Context, uid uuid.UUID) (Rowset, time.Time, error) {
	now := s.now()
	s.mu.Lock()
	if c, ok := s.cache[uid]; ok && now.Sub(c.at) < s.ttl {
		s.mu.Unlock()
		return c.st, c.created, nil
	}
	s.mu.Unlock()
	rs, err := s.db.QueryContext(ctx, `SELECT source, status, current_period_end, updated_at, cancel_at_period_end FROM entitlements WHERE user_id = $1`, uid)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer rs.Close()
	var out Rowset
	for rs.Next() {
		var r Row
		var end sql.NullTime
		if err := rs.Scan(&r.Source, &r.Status, &end, &r.UpdatedAt, &r.CancelAtPeriodEnd); err != nil {
			return nil, time.Time{}, err
		}
		if end.Valid {
			t := end.Time
			r.PeriodEnd = &t
		}
		out = append(out, r)
	}
	if err := rs.Err(); err != nil {
		return nil, time.Time{}, err
	}
	// The account's age decides which window length applies (against the cutoff). A missing row or a failed read leaves it zero.
	var created time.Time
	var ct sql.NullTime
	cerr := s.db.QueryRowContext(ctx, `SELECT created_at FROM users WHERE id = $1`, uid).Scan(&ct)
	if cerr == nil && ct.Valid {
		created = ct.Time
	}
	// With the Pro-only model on, the creation time decides whether the account has a trial or is grandfathered, so a failed read is an error
	// (callers fail open: Pro) and not a zero time that would read as an old free account. A missing row is a zero time, as before.
	if s.policy.On() && cerr != nil && !errors.Is(cerr, sql.ErrNoRows) {
		return nil, time.Time{}, cerr
	}
	// The Pro-only model's trial starts at the account's first real truck; read only for an account the model gives a trial to.
	if s.policy.On() && !created.IsZero() && !created.Before(s.policy.From) {
		var first sql.NullTime
		if err := s.db.QueryRowContext(ctx, `SELECT min(created_at) FROM vehicles WHERE user_id = $1 AND rivian_vehicle_id <> '' AND rivian_vehicle_id NOT LIKE 'electrafi-%'`, uid).Scan(&first); err != nil {
			return nil, time.Time{}, err
		}
		out = Rowset(s.policy.WithTrial(out, created, first.Time))
	}
	s.mu.Lock()
	if len(s.cache) >= s.maxCache {
		s.cache = map[uuid.UUID]cached{} // a bound, not an eviction policy: the table is small and a miss is one indexed read
	}
	s.cache[uid] = cached{st: out, created: created, at: now}
	s.mu.Unlock()
	return out, created, nil
}

// LivePaid is whether the account has a row of that paid source (stripe or apple) that still grants Pro now (active within its period, or
// past due within the grace). False for the demo, with billing off, and on a failed lookup. It is what tells a client that a purchase
// would pay twice: the strongest source reported by State hides a second one.
func (s *Service) LivePaid(ctx context.Context, uid uuid.UUID, source string) bool {
	if s == nil || !s.billing || s.db == nil || (s.demo != uuid.Nil && uid == s.demo) {
		return false
	}
	rows, err := s.rows(ctx, uid)
	if err != nil {
		return false
	}
	now := s.now()
	for _, r := range rows {
		if r.Source == source {
			if _, ok := grantEnd(r, now); ok {
				return true
			}
		}
	}
	return false
}

// ManageSubscription is true when billing is off but the account has a Stripe subscription that is not over: it keeps renewing whatever
// the flag says, so the client keeps showing the way to manage and cancel it (the Customer Portal, which works with billing off). With
// billing on the plan state says it all, so this is false then, and false for the demo and on a failed lookup.
func (s *Service) ManageSubscription(ctx context.Context, uid uuid.UUID) bool {
	if s == nil || s.billing || s.db == nil || !s.stripeManage.Load() {
		return false
	}
	rows, err := s.rows(ctx, uid)
	if err != nil {
		return false
	}
	for _, r := range rows {
		if r.Source == SourceStripe && r.Status != StatusEnded {
			return true
		}
	}
	return false
}
