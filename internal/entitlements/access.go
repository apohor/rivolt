package entitlements

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The Pro-only model (docs/PRO_ONLY_MODEL.md): from the switch instant a new account gets a trial of Pro on its own truck, then a grace, then
// recording pauses. Everything here is a pure function of the account's rows, its creation time, its first truck's time and three settings,
// so every replica agrees and nothing is stored or backfilled. With the switch instant unset (the default) nothing here applies and the plan
// is exactly what it was.

// Settings of the model.
const (
	// ProOnlyFromEnv is the switch instant (RFC 3339). Unset: no account is affected.
	ProOnlyFromEnv = "RIVOLT_PRO_ONLY_FROM"
	// TrialDaysEnv is the trial's length in whole days, 1 to MaxPolicyDays; unset means DefaultTrialDays.
	TrialDaysEnv = "RIVOLT_TRIAL_DAYS"
	// TrialGraceDaysEnv is the grace after the trial, the founding year, a grant or a subscription ends, in whole days, 1 to MaxPolicyDays;
	// unset means DefaultTrialGraceDays.
	TrialGraceDaysEnv = "RIVOLT_TRIAL_GRACE_DAYS"

	DefaultTrialDays      = 30
	DefaultTrialGraceDays = 7
	MaxPolicyDays         = 90
)

// Phases of an account under the model. Empty: the model is off.
const (
	PhaseTrial  = "trial"  // the trial is running (it has not started until the first truck is connected)
	PhaseGrace  = "grace"  // the trial, the founding year, a grant or a subscription ended less than the grace ago: still Pro, with a banner
	PhasePaused = "paused" // grace is over and nothing grants Pro: recording is paused, data is kept
	PhasePro    = "pro"    // Pro by anything else (a subscription, founding, a grant)
	PhaseFree   = "free"   // grandfathered: created before the switch and never founding; the free tier as it was
)

// Policy is the model's settings. The zero value is the model off.
type Policy struct {
	From  time.Time // switch instant (UTC); zero: off
	Trial time.Duration
	Grace time.Duration
}

// On reports whether the model applies at all.
func (p Policy) On() bool { return !p.From.IsZero() }

// ParsePolicy reads the three settings; a bad value is an error (the server refuses to start, like every cutoff).
func ParsePolicy(from, trialDays, graceDays string) (Policy, error) {
	p := Policy{Trial: DefaultTrialDays * 24 * time.Hour, Grace: DefaultTrialGraceDays * 24 * time.Hour}
	if raw := strings.TrimSpace(from); raw != "" {
		at, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return Policy{}, fmt.Errorf("%s: %q is not an RFC 3339 time", ProOnlyFromEnv, raw)
		}
		p.From = at.UTC().Truncate(time.Microsecond) // Postgres keeps microseconds; a finer instant would make the SQL and Go sides disagree
	}
	for _, f := range []struct {
		env, raw string
		dst      *time.Duration
	}{{TrialDaysEnv, trialDays, &p.Trial}, {TrialGraceDaysEnv, graceDays, &p.Grace}} {
		raw := strings.TrimSpace(f.raw)
		if raw == "" {
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > MaxPolicyDays {
			return Policy{}, fmt.Errorf("%s: %q is not a number of days from 1 to %d", f.env, raw, MaxPolicyDays)
		}
		*f.dst = time.Duration(n) * 24 * time.Hour
	}
	return p, nil
}

// WithTrial adds the account's synthetic trial row when the model gives it one: the account was created at or after the switch and has no
// real trial row. The trial starts at the first truck (firstTruck; zero until one is connected, when the row has no end), so a user who
// signs up and connects later does not lose days. The result is what Compute, ActiveTrialEnd and FreeUntil read, so the display, Stripe's
// trial_end and the gates need no second rule.
func (p Policy) WithTrial(rows []Row, created, firstTruck time.Time) []Row {
	if !p.On() || created.IsZero() || created.Before(p.From) {
		return rows
	}
	for _, r := range rows {
		if r.Source == SourceTrial {
			return rows
		}
	}
	r := Row{Source: SourceTrial, Status: StatusActive, UpdatedAt: created}
	if !firstTruck.IsZero() {
		end := firstTruck.Add(p.Trial)
		r.PeriodEnd = &end
	}
	out := make([]Row, 0, len(rows)+1)
	out = append(out, rows...)
	return append(out, r)
}

// Access is the account's phase under the model.
type Access struct {
	Phase string
	// GraceEnds is when the grace runs out, set only in PhaseGrace.
	GraceEnds *time.Time
	// GraceSource is the source whose end the grace follows (trial, founding, grant, stripe or apple), set only in PhaseGrace.
	GraceSource string
}

// Grandfathered reports whether the account stays on the free tier as it was: created before the switch and not founding at the switch (a
// founding row that had already stopped granting by then took nothing at the switch, so it does not count), or of unknown creation time (a
// failed lookup shows more, never less).
func (p Policy) Grandfathered(rows []Row, created time.Time) bool {
	if created.IsZero() {
		return true
	}
	if !created.Before(p.From) {
		return false
	}
	for _, r := range rows {
		if r.Source == SourceFounding {
			if stop := stoppedAt(r, p.From); stop == nil || stop.After(p.From) { // still granting at the switch
				return false
			}
		}
	}
	return true
}

// AccessFor is the phase at now. rows must already include the synthetic trial (Policy.WithTrial). Off: the zero Access.
func (p Policy) AccessFor(rows []Row, created time.Time, now time.Time) Access {
	if !p.On() {
		return Access{}
	}
	st := Compute(rows, now)
	if p.Grandfathered(rows, created) {
		if st.Pro {
			return Access{Phase: PhasePro}
		}
		return Access{Phase: PhaseFree}
	}
	if st.Pro {
		if st.Source == SourceTrial {
			return Access{Phase: PhaseTrial}
		}
		return Access{Phase: PhasePro}
	}
	// Not Pro: the grace follows the latest end of any row (a revoked row counts from when it stopped). A subscription's end counts too, as
	// the Terms say: a cancelled one from its period end, one whose payment failed from the end of its payment grace.
	var end *time.Time
	var src string
	for i := range rows {
		if !startsGrace(rows[i].Source) {
			continue
		}
		if at := stoppedAt(rows[i], now); at != nil && (end == nil || at.After(*end)) {
			end, src = at, rows[i].Source
		}
	}
	if end != nil {
		if ge := end.Add(p.Grace); now.Before(ge) {
			return Access{Phase: PhaseGrace, GraceEnds: &ge, GraceSource: src}
		}
	}
	return Access{Phase: PhasePaused}
}

// PausedSince is when a paused account stopped being Pro, its grace included: the latest moment any row stopped granting, plus the grace (a
// past-due paid row's stop already carries its payment grace, and the grace follows that). false when the account is not paused at now, or
// no row says when (the paused email then has no date to state and is not sent). rows must include the synthetic trial.
func (p Policy) PausedSince(rows []Row, created time.Time, now time.Time) (time.Time, bool) {
	if p.AccessFor(rows, created, now).Phase != PhasePaused {
		return time.Time{}, false
	}
	var since time.Time
	for i := range rows {
		at := stoppedAt(rows[i], now)
		if at == nil {
			continue
		}
		t := *at
		if startsGrace(rows[i].Source) {
			t = t.Add(p.Grace)
		}
		if t.After(since) {
			since = t
		}
	}
	if since.IsZero() || since.After(now) {
		return time.Time{}, false
	}
	return since, true
}

// startsGrace reports whether a row of this source starts the grace when it stops: every stored source (the five the entitlements table
// allows), so a non-grandfathered account always gets the grace before recording pauses.
func startsGrace(source string) bool {
	switch source {
	case SourceTrial, SourceFounding, SourceGrant, SourceStripe, SourceApple:
		return true
	}
	return false
}
