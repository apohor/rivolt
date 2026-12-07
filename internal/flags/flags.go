// Package flags owns the DB-backed operational flag table
// (migration 0003_flags.sql). It exposes one real flag today
// — rivian_upstream_paused, the kill switch wired into every
// Rivian-facing code path — but the shape generalises: add a new
// row, add a new accessor.
//
// # Design
//
// The hot path must never block on Postgres. A Store holds an
// in-process snapshot of the flag row and refreshes it on a
// ticker (default 10s). Every caller reads the snapshot, which
// is a plain atomic load — no DB round-trip, no mutex for readers.
//
// Operator writes (HTTP admin endpoint, future CLI) go straight
// to Postgres and immediately refresh the snapshot so the writer
// sees their own effect. Other replicas see the change on their
// next poll (p99 ≤ poll interval). That gap is intentional: a
// kill switch is a "within ~10 seconds the storm stops" contract,
// not a "within 10ms" one — the architecture doc sizes it that
// way on purpose.
//
// # Why not LISTEN/NOTIFY
//
// LISTEN/NOTIFY would close the cross-replica propagation gap to
// sub-second. It also doubles our Postgres connection assumptions
// (every pod needs a dedicated listen connection) and our failure
// surface (reconnect logic, missed notifies). 10s polling at
// 3-8 pods is one indexed SELECT per pod per 10s — cheap enough
// that the simplicity wins. Revisit when a pod count gets into
// the dozens.
package flags

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// KillSwitchName is the flags.name value for the Rivian upstream
// kill switch. Exported so tests and admin handlers can reference
// the same string the poller does.
const KillSwitchName = "rivian_upstream_paused"

// StatementEmailName gates the monthly statement email (operator flag;
// the user's own opt-in is separate). Same shape as AudienceState.
const StatementEmailName = "statement_email_enabled"

// DCFCAutoNetworkName gates DC fast charge network auto-detection with
// user verification (verify states, confirm, push). Same shape as
// AudienceState; off when the row is missing or malformed.
const DCFCAutoNetworkName = "dcfc_auto_network"

// RivianReceiptsName gates the sync of Rivian's charging receipts (what
// Rivian billed per session) into charges.receipt_*. Same shape as
// AudienceState; off when the row is missing or malformed, so the extra
// upstream calls start only for the users the operator names:
//
//	INSERT INTO flags (name, value, updated_by)
//	VALUES ('rivian_receipts', '{"users":["<user uuid>"]}', 'ops')
//	ON CONFLICT (name) DO UPDATE SET value = EXCLUDED.value, updated_at = now();
const RivianReceiptsName = "rivian_receipts"

// LiveDestinationName gates decoding of the car's navigation frames into
// the owner's Live destination (memory only, never stored). Same shape as
// AudienceState; off when the row is missing or malformed, so no frame is
// decoded for anyone the operator has not named:
//
//	INSERT INTO flags (name, value, updated_by)
//	VALUES ('live_destination', '{"users":["<user uuid>"]}', 'ops')
//	ON CONFLICT (name) DO UPDATE SET value = EXCLUDED.value, updated_at = now();
const LiveDestinationName = "live_destination"

// InactiveAccountPurgeName gates the deletion of accounts that never
// connected a vehicle (warned at day 90, deleted at day 120). Off when the
// row is missing or malformed. Enable it only after the privacy policy that
// promises the rule is published:
//
//	{"dry_run": true}        count candidates in the log, send and delete nothing
//	{"users": ["<uuid>"]}    act on those accounts only (a rehearsal)
//	{"all": true}            act on every eligible account
const InactiveAccountPurgeName = "inactive_account_purge"

// InactivePurgeState is the JSONB payload for InactiveAccountPurgeName.
type InactivePurgeState struct {
	// DryRun makes the job log candidate counts only: it sends no email and
	// deletes nothing, whatever All and Users say.
	DryRun bool     `json:"dry_run,omitempty"`
	All    bool     `json:"all,omitempty"`
	Users  []string `json:"users,omitempty"`
}

// Enabled reports whether the job may act (warn, delete) on userID: not in a
// dry run, and the user is named or All is set.
func (s InactivePurgeState) Enabled(userID string) bool {
	if s.DryRun {
		return false
	}
	return AudienceState{All: s.All, Users: s.Users}.Enabled(userID)
}

// TripPlannerEnabledName is the flags.name value gating the trip
// planner UI + endpoints. Default-off: when the row is missing or
// the JSON decodes to {enabled:false}, the planner stays hidden.
const TripPlannerEnabledName = "trip_planner_enabled"

// SignupCapName gates how many user accounts can exist at once.
// Read in the OIDC callback before users.insert; existing users
// signing back in are exempt.
const SignupCapName = "signup_cap"

// AICallCapName bounds how many LLM-backed calls a single user can
// make per day (trip advice, drive efficiency). Read by the AI
// budget gate before each call. Fail-open: a missing row or a
// non-positive limit means "no cap" — this is a cost backstop, not
// a security control, so it must never brick the feature.
const AICallCapName = "ai_call_cap"

// SleepSafeName lists the vehicles whose non-essential Rivian
// subscriptions are parked while the car reports it is asleep (see
// rivian.StateMonitor's sleep gate). An operator switch, flipped over
// psql with no deploy, e.g.:
//
//	INSERT INTO flags (name, value, updated_by)
//	VALUES ('sleep_safe_vehicles', '{"vehicles":["01-000000000"]}', 'ops')
//	ON CONFLICT (name) DO UPDATE SET value = EXCLUDED.value, updated_at = now();
//
// {"all": true} applies it to every vehicle; "except" opts vehicles
// back out (a control group): {"all": true, "except": ["01-…"]}.
const SleepSafeName = "sleep_safe_vehicles"

// WakeSafetyName holds the battery-drain experiment's wake-safety
// switches (D2). All off when the row is missing. Each switch selects
// vehicles like sleep_safe_vehicles (all / vehicles / except), so an
// experiment can run on a treatment group with the rest as control.
// Flipped over psql with no deploy, picked up within the poll
// interval:
//
//	INSERT INTO flags (name, value, updated_by)
//	VALUES ('wake_safety', '{"capture_off":{"all":true},
//	        "hold_asleep":{"vehicles":["01-…"]},"hold_check_every":"5m"}', 'ops')
//	ON CONFLICT (name) DO UPDATE SET value = EXCLUDED.value, updated_at = now();
//
// A malformed value is logged and read as all-off, never blocking the
// other flags. See WakeSafetyState.
const WakeSafetyName = "wake_safety"

// DefaultPollInterval is how often the Store refreshes its
// in-memory snapshot from Postgres. Chosen so a flipped flag
// takes effect in roughly the time a human can notice — on the
// same order as a Prometheus scrape interval.
const DefaultPollInterval = 10 * time.Second

// KillSwitchState is the JSONB payload stored in
// flags.value for rivian_upstream_paused. The extra fields let
// us track who flipped it and why without a schema migration per
// axis.
type KillSwitchState struct {
	Paused bool   `json:"paused"`
	Reason string `json:"reason,omitempty"`
	Actor  string `json:"actor,omitempty"`
}

// TripPlannerState is the JSONB payload for the trip-planner
// feature flag. Default zero value (Enabled=false) hides the
// planner UI and 404s its endpoints — chosen so missing rows
// or fresh installs stay locked down.
type TripPlannerState struct {
	Enabled bool   `json:"enabled"`
	Actor   string `json:"actor,omitempty"`
}

// SignupCapState is the JSONB payload for the signup cap. Zero
// (Limit=0) means "block all new signups" — fail-closed when the
// row is missing or malformed.
type SignupCapState struct {
	Limit int    `json:"limit"`
	Actor string `json:"actor,omitempty"`
}

// AICallCapState is the JSONB payload for the per-user daily AI
// call cap. DailyLimit <= 0 means "no cap" — fail-open, the
// opposite of SignupCap, because the row being absent should leave
// the AI features working rather than refusing every request.
type AICallCapState struct {
	DailyLimit int    `json:"daily_limit"`
	Actor      string `json:"actor,omitempty"`
}

// SleepSafeState is the JSONB payload for SleepSafeName. Vehicles are
// Rivian vehicle IDs (e.g. "01-000000000").
type SleepSafeState struct {
	All      bool     `json:"all,omitempty"`
	Vehicles []string `json:"vehicles,omitempty"`
	// Except opts vehicles out, even under All.
	Except []string `json:"except,omitempty"`
}

// VehicleSet selects vehicles by Rivian vehicle ID: every vehicle when
// All, else those in Vehicles; Except always wins.
type VehicleSet struct {
	All      bool     `json:"all,omitempty"`
	Vehicles []string `json:"vehicles,omitempty"`
	Except   []string `json:"except,omitempty"`
}

// Covers reports whether vehicleID is selected.
func (v VehicleSet) Covers(vehicleID string) bool {
	return SleepSafeState(v).Covers(vehicleID)
}

// WakeSafetyState is the JSONB payload for WakeSafetyName.
type WakeSafetyState struct {
	// CaptureOff drops the Parallax capture topics (CaptureRVMs) from
	// the drive-dynamics subscription, keeping GPS and drive dynamics.
	// Takes effect at the subscription's next reconnect (≤ ~3 min).
	CaptureOff VehicleSet `json:"capture_off"`
	// RestQuiet skips the periodic REST GetVehicleState poll while the
	// car reports asleep (drain experiment A). Don't combine with
	// HoldAsleep, whose wake checks are REST calls.
	RestQuiet VehicleSet `json:"rest_quiet"`
	// HoldAsleep stops vehicleState from resubscribing after Rivian's
	// ~3-min connection close while the car reports asleep. It
	// resubscribes as soon as anything shows the car awake, a REST
	// check every HoldCheckEvery finds it awake or moved, or after
	// HoldMax.
	HoldAsleep VehicleSet `json:"hold_asleep"`
	// Go durations; empty or invalid means the default, out-of-range
	// values are clamped (see CheckEvery, MaxHold).
	HoldCheckEvery string `json:"hold_check_every,omitempty"`
	HoldMax        string `json:"hold_max,omitempty"`
	Actor          string `json:"actor,omitempty"`
}

// Hold timing defaults and bounds.
const (
	DefaultHoldCheckEvery = 5 * time.Minute
	DefaultHoldMax        = 30 * time.Minute
)

// CheckEvery is the REST wake-check cadence while held, in [1m, 15m].
func (w WakeSafetyState) CheckEvery() time.Duration {
	return clampDuration(w.HoldCheckEvery, DefaultHoldCheckEvery, time.Minute, 15*time.Minute)
}

// MaxHold caps one hold, in [5m, 2h].
func (w WakeSafetyState) MaxHold() time.Duration {
	return clampDuration(w.HoldMax, DefaultHoldMax, 5*time.Minute, 2*time.Hour)
}

func clampDuration(v string, def, lo, hi time.Duration) time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(v))
	if err != nil || d <= 0 {
		return def
	}
	return min(max(d, lo), hi)
}

// AudienceState is the JSONB payload of a per-user flag (statement email,
// DCFC auto-detection, Rivian receipts). Users are rivolt user UUIDs; All
// turns the feature on for everyone.
type AudienceState struct {
	All   bool     `json:"all,omitempty"`
	Users []string `json:"users,omitempty"`
	Actor string   `json:"actor,omitempty"`
}

// Enabled reports whether the feature is on for userID.
func (s AudienceState) Enabled(userID string) bool {
	if s.All {
		return true
	}
	if userID == "" {
		return false
	}
	for _, u := range s.Users {
		if strings.EqualFold(strings.TrimSpace(u), userID) {
			return true
		}
	}
	return false
}

// Covers reports whether vehicleID is in sleep-safe mode.
func (s SleepSafeState) Covers(vehicleID string) bool {
	for _, v := range s.Except {
		if v == vehicleID {
			return false
		}
	}
	if s.All {
		return true
	}
	for _, v := range s.Vehicles {
		if v == vehicleID {
			return true
		}
	}
	return false
}

// Store is the runtime flag cache. Start() kicks off the background
// refresh; callers read via KillSwitch(). The type is safe for
// concurrent use: all readers hit atomic.Value, only the refresh
// goroutine mutates.
type Store struct {
	db     *sql.DB
	logger *slog.Logger
	poll   time.Duration

	// snapshot is the latest KillSwitchState, read by every
	// Rivian-facing code path. Stored as *KillSwitchState so we
	// can atomically swap the pointer on refresh.
	snapshot atomic.Pointer[KillSwitchState]

	// tripPlanner is the latest trip-planner flag state. Same
	// shape as snapshot — separate pointer because the two flags
	// are read on disjoint code paths and we want lock-free reads
	// for both.
	tripPlanner    atomic.Pointer[TripPlannerState]
	signupCap      atomic.Pointer[SignupCapState]
	aiCallCap      atomic.Pointer[AICallCapState]
	sleepSafe      atomic.Pointer[SleepSafeState]
	statementEmail atomic.Pointer[AudienceState]
	dcfcAutoNet    atomic.Pointer[AudienceState]
	rivianReceipts atomic.Pointer[AudienceState]
	liveDest       atomic.Pointer[AudienceState]
	inactivePurge  atomic.Pointer[InactivePurgeState]
	wakeSafety     atomic.Pointer[WakeSafetyState]

	startOnce sync.Once
}

// OpenStore builds a Store against the shared Postgres pool and
// primes the snapshot with a blocking read so the first
// KillSwitch() call after New never returns a zero value. A DB
// outage at startup is non-fatal — the snapshot defaults to
// "not paused" and the background loop keeps trying.
func OpenStore(ctx context.Context, d *sql.DB, logger *slog.Logger) (*Store, error) {
	if d == nil {
		return nil, errors.New("flags: nil db")
	}
	if logger == nil {
		logger = slog.Default()
	}
	s := &Store{db: d, logger: logger, poll: DefaultPollInterval}
	// Initial read. If it fails we still return a usable Store
	// with the default "not paused" state so the server boots.
	if err := s.refresh(ctx); err != nil {
		logger.Warn("flags: initial refresh failed; defaulting to safe values",
			"err", err.Error())
		s.snapshot.Store(&KillSwitchState{Paused: false})
		s.tripPlanner.Store(&TripPlannerState{Enabled: false})
		s.signupCap.Store(&SignupCapState{Limit: 0})
		s.aiCallCap.Store(&AICallCapState{DailyLimit: 0})
		s.sleepSafe.Store(&SleepSafeState{})
		s.statementEmail.Store(&AudienceState{})
		s.wakeSafety.Store(&WakeSafetyState{})
	}
	return s, nil
}

// Start launches the refresh loop. Safe to call multiple times;
// only the first invocation takes effect. The loop exits when
// ctx is cancelled.
func (s *Store) Start(ctx context.Context) {
	s.startOnce.Do(func() {
		go s.loop(ctx)
	})
}

func (s *Store) loop(ctx context.Context) {
	t := time.NewTicker(s.poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.refresh(ctx); err != nil {
				s.logger.Warn("flags refresh failed", "err", err.Error())
			}
		}
	}
}

// Tracked is every flag name the Store reads.
var Tracked = []string{KillSwitchName, TripPlannerEnabledName, SignupCapName, AICallCapName, SleepSafeName, WakeSafetyName, StatementEmailName, DCFCAutoNetworkName, RivianReceiptsName, LiveDestinationName, InactiveAccountPurgeName}

// Decode reads a stored value of a tracked flag the way the running code
// does: unknown keys are ignored and, when the value doesn't decode at all,
// the flag's safe state comes back with the error (for the kill switch the
// Store keeps its last value instead; see refresh). Durations
// are kept as stored; WakeSafetyState's CheckEvery and MaxHold clamp them.
// The admin site shows a flag's effective state from this, so it can never
// show off what the code treats as on. A name it doesn't cover is an error
// and a nil state.
func Decode(name string, raw []byte) (any, error) {
	dec := func(dst any) error {
		if len(bytes.TrimSpace(raw)) == 0 {
			return nil
		}
		return json.Unmarshal(raw, dst)
	}
	switch name {
	case SleepSafeName:
		var st SleepSafeState
		if err := dec(&st); err != nil {
			return SleepSafeState{}, err
		}
		return st, nil
	case InactiveAccountPurgeName:
		var st InactivePurgeState
		if err := dec(&st); err != nil {
			return InactivePurgeState{}, err
		}
		return st, nil
	case WakeSafetyName:
		var st WakeSafetyState
		if err := dec(&st); err != nil {
			return WakeSafetyState{}, err
		}
		return st, nil
	case StatementEmailName, DCFCAutoNetworkName, RivianReceiptsName, LiveDestinationName:
		var st AudienceState
		if err := dec(&st); err != nil {
			return AudienceState{}, err
		}
		return st, nil
	case KillSwitchName:
		// The zero state comes back with the error, but the Store does not
		// apply it: a kill switch that doesn't decode keeps the last value
		// this pod read (see refresh), so a typo neither pauses Rivian
		// traffic nor lets it resume.
		var st KillSwitchState
		if err := dec(&st); err != nil {
			return KillSwitchState{}, err
		}
		return st, nil
	case TripPlannerEnabledName:
		var st TripPlannerState
		if err := dec(&st); err != nil {
			return TripPlannerState{}, err
		}
		return st, nil
	case SignupCapName:
		// Limit 0 blocks every new signup: fail-closed.
		var st SignupCapState
		if err := dec(&st); err != nil {
			return SignupCapState{}, err
		}
		return st, nil
	case AICallCapName:
		// DailyLimit 0 is no cap: fail-open, a cost backstop only.
		var st AICallCapState
		if err := dec(&st); err != nil {
			return AICallCapState{}, err
		}
		return st, nil
	}
	return nil, fmt.Errorf("flags: %q is not read leniently", name)
}

// refresh reads every tracked flag row from Postgres in one query
// and swaps each into its respective snapshot pointer. Rows that
// aren't present fall back to safe defaults (not-paused for the
// kill switch; planner disabled). A row that doesn't decode never
// fails the refresh: see the loop.
func (s *Store) refresh(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, `SELECT name, value FROM flags WHERE name = ANY($1)`, Tracked)
	if err != nil {
		return fmt.Errorf("select flags: %w", err)
	}
	defer rows.Close()
	kill := KillSwitchState{Paused: false}
	planner := TripPlannerState{Enabled: false}
	signupCap := SignupCapState{Limit: 0}
	aiCallCap := AICallCapState{DailyLimit: 0}
	sleepSafe := SleepSafeState{}
	statementEmail := AudienceState{}
	dcfcAutoNet := AudienceState{}
	rivianReceipts := AudienceState{}
	liveDest := AudienceState{}
	inactivePurge := InactivePurgeState{}
	wakeSafety := WakeSafetyState{}
	for rows.Next() {
		var name string
		var raw []byte
		if err := rows.Scan(&name, &raw); err != nil {
			return fmt.Errorf("scan flag row: %w", err)
		}
		// Every tracked flag reads leniently (Decode): unknown keys are
		// ignored, and a row that doesn't decode never stops the other flags
		// from refreshing. It reads as the flag's safe state (planner off,
		// signups blocked, no AI cap, the others off), except the kill
		// switch, which keeps the last value this pod read.
		v, err := Decode(name, raw)
		if err != nil && name == KillSwitchName {
			s.logger.Error("flags: malformed, keeping the last kill switch value", "flag", name, "err", err.Error())
			if p := s.snapshot.Load(); p != nil {
				kill = *p
			}
			continue
		}
		if err != nil {
			s.logger.Warn("flags: malformed, treating as off", "flag", name, "err", err.Error())
		}
		switch st := v.(type) {
		case KillSwitchState:
			kill = st
		case TripPlannerState:
			planner = st
		case SignupCapState:
			signupCap = st
		case AICallCapState:
			aiCallCap = st
		case SleepSafeState:
			sleepSafe = st
		case InactivePurgeState:
			inactivePurge = st
		case WakeSafetyState:
			wakeSafety = st
		case AudienceState:
			switch name {
			case StatementEmailName:
				statementEmail = st
			case DCFCAutoNetworkName:
				dcfcAutoNet = st
			case RivianReceiptsName:
				rivianReceipts = st
			case LiveDestinationName:
				liveDest = st
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate flag rows: %w", err)
	}
	s.snapshot.Store(&kill)
	s.tripPlanner.Store(&planner)
	s.signupCap.Store(&signupCap)
	s.aiCallCap.Store(&aiCallCap)
	s.sleepSafe.Store(&sleepSafe)
	s.statementEmail.Store(&statementEmail)
	s.dcfcAutoNet.Store(&dcfcAutoNet)
	s.rivianReceipts.Store(&rivianReceipts)
	s.liveDest.Store(&liveDest)
	s.inactivePurge.Store(&inactivePurge)
	s.wakeSafety.Store(&wakeSafety)
	return nil
}

// WakeSafety returns the cached wake-safety switches. Lock-free.
func (s *Store) WakeSafety() WakeSafetyState {
	if s == nil {
		return WakeSafetyState{}
	}
	p := s.wakeSafety.Load()
	if p == nil {
		return WakeSafetyState{}
	}
	return *p
}

// DCFCAutoNetwork returns the cached DC fast charge auto-detection flag
// (Enabled(userID)). Lock-free; off when the row is missing.
func (s *Store) DCFCAutoNetwork() AudienceState {
	if s == nil {
		return AudienceState{}
	}
	p := s.dcfcAutoNet.Load()
	if p == nil {
		return AudienceState{}
	}
	return *p
}

// RivianReceipts returns the cached per-user receipts-sync flag
// (Enabled(userID)). Lock-free; off when the row is missing.
func (s *Store) RivianReceipts() AudienceState {
	if s == nil {
		return AudienceState{}
	}
	p := s.rivianReceipts.Load()
	if p == nil {
		return AudienceState{}
	}
	return *p
}

// LiveDestination returns the cached per-user live-destination flag
// (Enabled(userID)). Lock-free; off when the row is missing.
func (s *Store) LiveDestination() AudienceState {
	if s == nil {
		return AudienceState{}
	}
	p := s.liveDest.Load()
	if p == nil {
		return AudienceState{}
	}
	return *p
}

// SetLiveDestination persists the live-destination audience (named users, or
// everyone) and refreshes the local snapshot; peers pick it up on the next
// poll. With all set the user list is not kept.
func (s *Store) SetLiveDestination(ctx context.Context, all bool, users []string, actor string) error {
	st := AudienceState{All: all, Users: users, Actor: actor}
	if all {
		st.Users = nil
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO flags (name, value, updated_at, updated_by)
		VALUES ($1, $2, now(), $3)
		ON CONFLICT (name) DO UPDATE
			SET value = EXCLUDED.value,
			    updated_at = EXCLUDED.updated_at,
			    updated_by = EXCLUDED.updated_by
	`, LiveDestinationName, raw, actor)
	if err != nil {
		return fmt.Errorf("upsert flag %q: %w", LiveDestinationName, err)
	}
	s.liveDest.Store(&st)
	return nil
}

// InactiveAccountPurge returns the cached purge flag. Lock-free; off (not
// even a dry run) when the row is missing.
func (s *Store) InactiveAccountPurge() InactivePurgeState {
	if s == nil {
		return InactivePurgeState{}
	}
	p := s.inactivePurge.Load()
	if p == nil {
		return InactivePurgeState{}
	}
	return *p
}

// StatementEmail returns the cached operator flag for the monthly
// statement email. Lock-free; off when the row is missing.
func (s *Store) StatementEmail() AudienceState {
	if s == nil {
		return AudienceState{}
	}
	p := s.statementEmail.Load()
	if p == nil {
		return AudienceState{}
	}
	return *p
}

// SetStatementEmail persists the operator flag and refreshes the local
// snapshot.
func (s *Store) SetStatementEmail(ctx context.Context, st AudienceState, actor string) error {
	st.Actor = actor
	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO flags (name, value, updated_at, updated_by)
		VALUES ($1, $2, now(), $3)
		ON CONFLICT (name) DO UPDATE
			SET value = EXCLUDED.value,
			    updated_at = EXCLUDED.updated_at,
			    updated_by = EXCLUDED.updated_by
	`, StatementEmailName, raw, actor)
	if err != nil {
		return fmt.Errorf("upsert flag %q: %w", StatementEmailName, err)
	}
	s.statementEmail.Store(&st)
	return nil
}

// SleepSafe returns the cached sleep-safe vehicle list. Lock-free;
// the monitor's sleep gate reads it every second per vehicle.
func (s *Store) SleepSafe() SleepSafeState {
	p := s.sleepSafe.Load()
	if p == nil {
		return SleepSafeState{}
	}
	return *p
}

// KillSwitch returns the current cached kill-switch state. Cheap
// — one atomic load. Safe to call on every outbound request.
// Returns the zero value (Paused: false) when the Store was
// opened against a DB where the migration hasn't been applied.
func (s *Store) KillSwitch() KillSwitchState {
	p := s.snapshot.Load()
	if p == nil {
		return KillSwitchState{}
	}
	return *p
}

// SetKillSwitch persists a new kill-switch state and immediately
// refreshes the local snapshot so the caller observes their own
// write. `actor` is stored on the row for audit trails; pass the
// username of whoever flipped the switch (or "system:reason" for
// automated trips).
func (s *Store) SetKillSwitch(ctx context.Context, paused bool, reason, actor string) error {
	st := KillSwitchState{Paused: paused, Reason: reason, Actor: actor}
	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO flags (name, value, updated_at, updated_by)
		VALUES ($1, $2, now(), $3)
		ON CONFLICT (name) DO UPDATE
			SET value = EXCLUDED.value,
			    updated_at = EXCLUDED.updated_at,
			    updated_by = EXCLUDED.updated_by
	`, KillSwitchName, raw, actor)
	if err != nil {
		return fmt.Errorf("upsert flag %q: %w", KillSwitchName, err)
	}
	s.snapshot.Store(&st)
	return nil
}

// TripPlanner returns the current cached trip-planner flag state.
// Same lock-free read shape as KillSwitch.
func (s *Store) TripPlanner() TripPlannerState {
	p := s.tripPlanner.Load()
	if p == nil {
		return TripPlannerState{}
	}
	return *p
}

// SetTripPlanner persists a new trip-planner flag state.
func (s *Store) SetTripPlanner(ctx context.Context, enabled bool, actor string) error {
	st := TripPlannerState{Enabled: enabled, Actor: actor}
	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO flags (name, value, updated_at, updated_by)
		VALUES ($1, $2, now(), $3)
		ON CONFLICT (name) DO UPDATE
			SET value = EXCLUDED.value,
			    updated_at = EXCLUDED.updated_at,
			    updated_by = EXCLUDED.updated_by
	`, TripPlannerEnabledName, raw, actor)
	if err != nil {
		return fmt.Errorf("upsert flag %q: %w", TripPlannerEnabledName, err)
	}
	s.tripPlanner.Store(&st)
	return nil
}

// SignupCap returns the current cached signup-cap state. Cheap
// atomic load; safe on the OIDC callback hot path.
func (s *Store) SignupCap() SignupCapState {
	p := s.signupCap.Load()
	if p == nil {
		return SignupCapState{}
	}
	return *p
}

// SetSignupCap persists a new signup cap and refreshes the local
// snapshot so the caller observes their own write immediately.
func (s *Store) SetSignupCap(ctx context.Context, limit int, actor string) error {
	if limit < 0 {
		return errors.New("flags: signup cap must be non-negative")
	}
	st := SignupCapState{Limit: limit, Actor: actor}
	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO flags (name, value, updated_at, updated_by)
		VALUES ($1, $2, now(), $3)
		ON CONFLICT (name) DO UPDATE
			SET value = EXCLUDED.value,
			    updated_at = EXCLUDED.updated_at,
			    updated_by = EXCLUDED.updated_by
	`, SignupCapName, raw, actor)
	if err != nil {
		return fmt.Errorf("upsert flag %q: %w", SignupCapName, err)
	}
	s.signupCap.Store(&st)
	return nil
}

// AICallCap returns the current cached per-user daily AI call cap.
// Cheap atomic load; safe to call before every LLM-backed request.
// Returns the zero value (DailyLimit: 0 = no cap) when the row is
// absent — the fail-open posture the gate relies on.
func (s *Store) AICallCap() AICallCapState {
	p := s.aiCallCap.Load()
	if p == nil {
		return AICallCapState{}
	}
	return *p
}

// SetAICallCap persists a new per-user daily AI call cap and
// refreshes the local snapshot so the caller observes their own
// write immediately. A non-positive limit disables the cap.
func (s *Store) SetAICallCap(ctx context.Context, dailyLimit int, actor string) error {
	st := AICallCapState{DailyLimit: dailyLimit, Actor: actor}
	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO flags (name, value, updated_at, updated_by)
		VALUES ($1, $2, now(), $3)
		ON CONFLICT (name) DO UPDATE
			SET value = EXCLUDED.value,
			    updated_at = EXCLUDED.updated_at,
			    updated_by = EXCLUDED.updated_by
	`, AICallCapName, raw, actor)
	if err != nil {
		return fmt.Errorf("upsert flag %q: %w", AICallCapName, err)
	}
	s.aiCallCap.Store(&st)
	return nil
}
