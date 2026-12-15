// Package leases coordinates per-vehicle ownership across multiple
// rivolt pods so each vehicle is subscribed by exactly one process.
//
// Mechanism (see migration 0011):
//
//   - The `subscription_leases` table pins a vehicle to a pod_id.
//   - Acquire() inserts a row, or "steals" one whose expires_at is
//     in the past via INSERT ... ON CONFLICT DO UPDATE WHERE.
//   - Renew() bumps renewed_at + expires_at on rows we own.
//   - ReleaseAll() deletes our rows on SIGTERM so a planned restart
//     hands ownership over without waiting for the TTL.
//
// Coordinator is the run loop that ties Store to a callback surface:
// "tell me when I gain a vehicle, tell me when I lose one." The
// state-monitor goroutine wires those callbacks to EnsureSubscribed
// / Unsubscribe so the WS subscription set tracks lease ownership.
//
// Trade-offs:
//   - Acquisition is opportunistic — every pod tries every vehicle
//     each cycle. At 1000 vehicles / 3-8 pods that's a few hundred
//     INSERTs every 30s, which Postgres eats trivially. Consistent-
//     hashing the vehicle set across pods is a future optimization
//     when the storm becomes visible in pg_stat_statements.
//   - The TTL has to be long enough that a pod under load doesn't
//     lose its leases mid-renew, and short enough that a crashed pod's
//     vehicles aren't stale for too long. 2 minutes is the
//     architecture-doc default; renew every 30s gives 4x headroom.
package leases

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultTTL is the lease lifetime stamped on each Acquire/Renew.
// Pods renew every TTL/4 — see Coordinator.reconcileInterval.
const DefaultTTL = 2 * time.Minute

// Store is the data-access layer for the subscription_leases table.
// All methods are safe to call concurrently.
type Store struct {
	db    *sql.DB
	podID string
	ttl   time.Duration

	// groups are the fence tokens of the group leases held as of the last
	// RenewGroups, by group id. Guarded by groupMu.
	groupMu sync.Mutex
	groups  map[string]int64
	// vehicleGroup is the vehicle -> group map of the last lead pass; stolenAt is when each group
	// was last taken from a holder that had not released it (for the warm-up).
	vehicleGroup map[string]string
	stolenAt     map[string]time.Time
	// priorOf is, for each group this pod took in an acquire pass, how it came free: the previous holder's release time and the reason
	// (see Prior). A vehicle's coordinator takes it once, for the hand-off measurement.
	priorOf   map[string]Prior
	gen       string    // SetGeneration
	groupOKAt time.Time // when the last successful RenewGroups was sent (monotonic)
	lead      bool      // lead mode: the group lease decides ownership (groups_lead.go)
	draining  bool
	// quietSig and quietN count the lead passes in a row that saw the same live pod set and held the same groups (groups_lead.go).
	quietSig string
	quietN   int

	// userGroup caches the user -> group answer FenceUser reads (groupOfUser); lookupUserGroup replaces the query in tests.
	userGroupMu     sync.Mutex
	userGroup       map[string]userGroupEntry
	lookupUserGroup func(ctx context.Context, uid string) (string, bool, error)
}

// NewStore wraps a *sql.DB and pins the calling pod's identity. The
// pod_id should be stable for the process lifetime — typically the
// k8s pod name via the downward API. An empty pod_id is a
// configuration bug; NewStore returns an error rather than letting
// every pod share an identity (which would silently disable the
// whole coordination layer).
func NewStore(db *sql.DB, podID string) (*Store, error) {
	if db == nil {
		return nil, errors.New("leases: nil *sql.DB")
	}
	if podID == "" {
		return nil, errors.New("leases: empty pod_id (set RIVOLT_POD_ID via downward API)")
	}
	return &Store{db: db, podID: podID, ttl: DefaultTTL, groups: map[string]int64{}, stolenAt: map[string]time.Time{}, priorOf: map[string]Prior{}}, nil
}

// PodID returns the identity this Store acquires leases under.
func (s *Store) PodID() string { return s.podID }

// Acquire attempts to claim ownership of vehicleID. Returns true if
// this pod now owns the lease (newly inserted OR successfully stolen
// from an expired holder), false if a healthy lease held by another
// pod blocked the claim.
//
// The single SQL statement does both insert-and-steal in one atomic
// step so two pods racing on the same expired lease both can't win:
// Postgres' row-level lock during ON CONFLICT serializes them.
func (s *Store) Acquire(ctx context.Context, vehicleID string) (bool, error) {
	// One pod holds all of a user's vehicles: Rivian's gateway takes one
	// connection per session token, so a user split across pods would have them
	// kick each other off. The check and the insert run under a per-user advisory
	// lock; without it two pods acquiring two different vehicles of one user both
	// pass the check (write skew). A Rivian id can belong to several users (the
	// same VIN under two accounts), so every such user is locked, in sorted order
	// so two pods never take the same pair the other way round.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("acquire %s: %w", vehicleID, err)
	}
	defer func() { _ = tx.Rollback() }()

	users, err := vehicleUsers(ctx, tx, vehicleID)
	if err != nil {
		return false, fmt.Errorf("acquire %s: %w", vehicleID, err)
	}
	for _, u := range users {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('lease-user:' || $1::text, 0))`, u); err != nil {
			return false, fmt.Errorf("acquire %s: lock: %w", vehicleID, err)
		}
	}

	// The SELECT ... WHERE NOT EXISTS guards the fresh-insert path (the ON
	// CONFLICT predicate only filters the update path): refused when another pod
	// holds an unexpired lease on a different vehicle of the same user group (users
	// linked through a shared Rivian id; see userGroups).
	const q = `
        INSERT INTO subscription_leases (vehicle_id, pod_id, acquired_at, renewed_at, expires_at)
        SELECT $1, $2, now(), now(), now() + $3::interval
         WHERE NOT EXISTS (
               SELECT 1
                 FROM subscription_leases l
                 JOIN vehicles lv ON lv.rivian_vehicle_id = l.vehicle_id
                WHERE lv.user_id::text = ANY($4::text[])
                  AND l.vehicle_id <> $1
                  AND l.pod_id <> $2
                  AND l.expires_at > now())
        ON CONFLICT (vehicle_id) DO UPDATE
            SET pod_id      = EXCLUDED.pod_id,
                acquired_at = EXCLUDED.acquired_at,
                renewed_at  = EXCLUDED.renewed_at,
                expires_at  = EXCLUDED.expires_at
            -- Only steal when (a) the existing lease has expired or
            -- (b) we already own it (idempotent re-acquire). The
            -- second clause makes Acquire safe to retry without
            -- racing the renew loop.
            WHERE subscription_leases.expires_at < now()
               OR subscription_leases.pod_id = EXCLUDED.pod_id
        RETURNING pod_id`

	var winner string
	err = tx.QueryRowContext(ctx, q, vehicleID, s.podID, fmt.Sprintf("%d seconds", int(s.ttl.Seconds())), users).Scan(&winner)
	if errors.Is(err, sql.ErrNoRows) {
		// Nothing written: a healthy lease held by another pod, or a sibling of
		// this user's held elsewhere. Not our error, just not our turn.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("acquire %s: %w", vehicleID, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("acquire %s: commit: %w", vehicleID, err)
	}
	return winner == s.podID, nil
}

// userGroups is a CTE labelling every user with the smallest id of the group of
// users linked through a shared Rivian id (the same VIN under two accounts).
// Most users are a group of one. Acquire and SplitVehicles must use the same
// groups: if only one did, one would refuse what the other keeps and the pods
// would flap. (Without the linking, user A {X, Y} and user B {Y, Z} with pod 1 on
// X and pod 2 on Z leave Y refused on both pods and unrecorded.)
var userGroups = userGroupsSQL(false)

// userGroupsSQL builds the CTE. With userLevel (RIVOLT_OWNER_DISCOVERY, single-owner M4-2b) a user with no vehicle row at all is a group of one
// (gid = their own id), so a linked account with no vehicle yet has an owner too: the owner's discovery looks the vehicles up (a vehicle-less
// user used to have no group, so no lease and nobody to look them up). Users with vehicles are grouped exactly as before.
func userGroupsSQL(userLevel bool) string {
	extra := ""
	if userLevel {
		extra = `
	    UNION ALL
	    SELECT u.id AS user_id, u.id::text AS gid FROM users u
	     WHERE NOT EXISTS (SELECT 1 FROM vehicles v WHERE v.user_id = u.id)`
	}
	return `
	WITH RECURSIVE edges AS (
	    SELECT DISTINCT v1.user_id AS a, v2.user_id AS b
	      FROM vehicles v1 JOIN vehicles v2 ON v2.rivian_vehicle_id = v1.rivian_vehicle_id
	), reach(a, b) AS (
	    SELECT a, b FROM edges
	    UNION
	    SELECT r.a, e.b FROM reach r JOIN edges e ON e.a = r.b
	), grp AS (
	    SELECT a AS user_id, min(b::text) AS gid FROM reach GROUP BY a` + extra + `
	)`
}

// SetUserLevelGroups turns on user-level groups for vehicle-less users. Call it once at boot, before any Store runs a pass; it is not safe to
// flip while passes are running.
func SetUserLevelGroups(on bool) { userGroups = userGroupsSQL(on) }

// vehicleUsers returns every user in the group of the users that have a vehicles
// row for this Rivian id, sorted (the lock order). None for a vehicle with no row.
func vehicleUsers(ctx context.Context, tx *sql.Tx, vehicleID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, userGroups+`
	SELECT DISTINCT g2.user_id::text
	  FROM vehicles v
	  JOIN grp g1 ON g1.user_id = v.user_id
	  JOIN grp g2 ON g2.gid = g1.gid
	 WHERE v.rivian_vehicle_id = $1
	 ORDER BY 1`, vehicleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// SplitVehicles lists the vehicles this pod holds whose user also has an
// unexpired lease on another vehicle held by a pod with a LOWER pod id. Such a
// user is split across pods; the greater pod id gives its share up, so both
// pods never release at once and the split converges. The Coordinator releases
// them (unsubscribe first, then Release).
func (s *Store) SplitVehicles(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, userGroups+`
        SELECT DISTINCT l.vehicle_id
          FROM subscription_leases l
          JOIN vehicles v  ON v.rivian_vehicle_id = l.vehicle_id
          JOIN grp g1      ON g1.user_id = v.user_id
          JOIN grp g2      ON g2.gid = g1.gid
          JOIN vehicles v2 ON v2.user_id = g2.user_id
          JOIN subscription_leases l2 ON l2.vehicle_id = v2.rivian_vehicle_id
         WHERE l.pod_id = $1
           AND l2.vehicle_id <> l.vehicle_id
           AND l2.pod_id < $1
           AND l2.expires_at > now()`, s.podID)
	if err != nil {
		return nil, fmt.Errorf("split vehicles: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Renew extends every lease this pod currently owns. Returns the
// vehicleIDs that are still owned after the renew (i.e. weren't
// stolen out from under us between the previous reconcile and now).
//
// A vehicle missing from the result set is one we lost ownership
// of — the caller (Coordinator) translates that into an Unsubscribe
// callback so the WS subscription is torn down promptly.
func (s *Store) Renew(ctx context.Context) ([]string, error) {
	const q = `
        UPDATE subscription_leases
           SET renewed_at = now(),
               expires_at = now() + $2::interval
         WHERE pod_id = $1
        RETURNING vehicle_id`

	rows, err := s.db.QueryContext(ctx, q, s.podID, fmt.Sprintf("%d seconds", int(s.ttl.Seconds())))
	if err != nil {
		return nil, fmt.Errorf("renew: %w", err)
	}
	defer rows.Close()

	var owned []string
	for rows.Next() {
		var vid string
		if err := rows.Scan(&vid); err != nil {
			return nil, fmt.Errorf("renew scan: %w", err)
		}
		owned = append(owned, vid)
	}
	return owned, rows.Err()
}

// MarkAccessRefused stamps (refused) or clears this pod's lease row for vehicleID: the Grafana rule for silent leased trucks skips a vehicle
// whose stamp is fresh. A pod that holds no lease row for the vehicle changes nothing. Called on every publish tick while refused, so a
// holder that dies leaves a stamp that goes stale on its own.
func (s *Store) MarkAccessRefused(ctx context.Context, vehicleID string, refused bool) error {
	q := `UPDATE subscription_leases SET access_refused_seen_at = NULL WHERE vehicle_id = $1 AND pod_id = $2 AND access_refused_seen_at IS NOT NULL`
	if refused {
		q = `UPDATE subscription_leases SET access_refused_seen_at = now() WHERE vehicle_id = $1 AND pod_id = $2`
	}
	if _, err := s.db.ExecContext(ctx, q, vehicleID, s.podID); err != nil {
		return fmt.Errorf("mark access refused %s: %w", vehicleID, err)
	}
	return nil
}

// Release drops a single lease. Used when a vehicle disappears from
// /api/vehicles (e.g. the user removed it) so we don't keep
// pretending to own a no-longer-existing subscription.
func (s *Store) Release(ctx context.Context, vehicleID string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM subscription_leases WHERE vehicle_id = $1 AND pod_id = $2`,
		vehicleID, s.podID,
	)
	if err != nil {
		return fmt.Errorf("release %s: %w", vehicleID, err)
	}
	return nil
}

// ReleaseAll drops every lease owned by this pod. Called from the
// SIGTERM hook so a graceful shutdown hands ownership to surviving
// pods on their NEXT reconcile cycle (no waiting for the TTL).
func (s *Store) ReleaseAll(ctx context.Context) (int, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM subscription_leases WHERE pod_id = $1`,
		s.podID,
	)
	if err != nil {
		return 0, fmt.Errorf("release-all: %w", err)
	}
	n, _ := res.RowsAffected()
	// The group rows go with the vehicle rows; a failure here only leaves them to expire.
	_ = s.releaseGroups(ctx)
	return int(n), nil
}

// Coordinator runs the lease reconciliation loop and bridges
// Acquire/lose events to subscription start/stop callbacks.
//
// Lifecycle:
//
//	c := NewCoordinator(store, vehicles, onAcquire, onRelease, logger)
//	go c.Run(ctx)             // ticks every reconcileInterval
//	defer c.Shutdown(ctx)     // calls ReleaseAll
type Coordinator struct {
	store storeAPI
	log   *slog.Logger

	// vehicles returns the full set of vehicleIDs the cluster cares
	// about. Source of truth varies — usually a "list every distinct
	// vehicle_id from the vehicles table" closure. Returning a fresh
	// slice each call is fine; reconcile makes its own copy.
	vehicles func(ctx context.Context) ([]string, error)

	// onAcquire is fired when reconciliation transitions a vehicle
	// from unowned-by-us to owned-by-us. onRelease fires the inverse.
	// Both run synchronously inside the reconcile loop; long-running
	// work should hand off to a goroutine.
	onAcquire func(vehicleID string)
	onRelease func(vehicleID string)

	// onCountChange fires after every reconcile with the current
	// owned-lease count. The metrics package wires this to the
	// rivolt_subscription_leases gauge. Optional.
	onCountChange func(count int)
	// onReconcile hears what started each reconcile pass (start, tick, signal, other); signalled marks that a peer's release signal is among
	// the reasons pending (the trigger channel coalesces, so the reason is a flag, not a message).
	onReconcile func(trigger string)
	signalled   atomic.Bool

	// onGroups and onDryRun report the group leases (SetGroupObserver).
	onGroups func(held int)
	onDryRun func(source string, rejected int)

	// authoritative, when set, returns the vehicle IDs this pod should
	// hold a lease for right now. A lease this pod owns whose vehicle is
	// absent from the set is reaped: reconcile releases it and fires
	// onRelease so the stale subscription is torn down instead of
	// renewed forever. A vehicle leaves the set when it stops being
	// subscribable - the owner deleted their account (vehicles row gone)
	// or disconnected (stored session gone). Acquisition is gated on the
	// same set so a self-referential vehicle source (the leases table
	// feeds its own candidate list) can't resurrect a vehicle that
	// should no longer be leased. The coordinator treats the set as
	// opaque; what makes a vehicle authoritative is the caller's
	// predicate. nil disables reaping - single-binary boot and tests
	// keep the pre-existing behaviour.
	authoritative func(ctx context.Context) ([]string, error)

	reconcileInterval time.Duration

	// trigger lets external callers (e.g. the StateMonitor's
	// post-RefreshVehicleInfo goroutine) ask the coordinator to
	// reconcile immediately rather than wait for the next tick.
	// Buffered cap-1 with non-blocking send: many simultaneous
	// pokes coalesce into a single reconcile.
	trigger chan struct{}

	mu    sync.Mutex
	owned map[string]struct{}
	// closing is set when Shutdown begins: a reconcile already in flight must not
	// acquire, resubscribe or heal anything from then on, or it could start a vehicle
	// Shutdown just stopped, right before the lease is released. Guarded by mu.
	closing bool

	// signal tells peers about released groups and hears theirs (G1a); nil: the tick alone. sigAt/sigMu rate-limit the sends.
	signal ReleaseSignal
	sigMu  sync.Mutex
	sigAt  time.Time

	// streaming, when set, reports whether this pod is actually
	// subscribed to a vehicle it holds the lease for. Holding a lease
	// without a subscription is silent data loss: Sep 7–27 2026, two
	// trucks recorded nothing for 20 days while their lease was renewed
	// every tick, because onAcquire only fires on acquisition. Reconcile
	// re-fires onAcquire for such a vehicle (EnsureSubscribed is
	// idempotent), at most every unstreamedRetry, and reports each
	// episode once to onUnstreamed (a metric) with a Warn. nil disables
	// the check.
	streaming    func(vehicleID string) bool
	onUnstreamed func(vehicleID string)
	// unstreamedGauge, when set, gets the number of vehicles in an episode after every check: the alert waits on it staying above 0,
	// so a subscription that restarts within a minute (a roll, a restart) does not page.
	unstreamedGauge func(n int)

	// activity, when set (lead mode), says what a vehicle this pod runs is doing, so a shed never
	// takes a group with an open drive or charge and prefers a sleeping one, and a vehicle whose
	// group changed mid-session takes its new group along (Coordinator.SetActivityCheck). onShed is
	// told each shed decision: "idle", "awake" or "deferred" (every group over the share busy).
	activity func(vehicleID string) Activity
	onShed   func(choice string)
	// onQuietShed is told each shed the quiet rule alone caused (the pod holds no more than the fair share).
	onQuietShed func()

	// The idle-first drain (SetDrain, P2b): a draining pod hands over up to drainPerPass groups a pass, idle first, and keeps a group
	// with an open drive until it ends or drainCap has passed since the drain began (drainCap 0: never in a pass, shutdown does it).
	// onMove is told each group handed over, with its reason. Guarded by mu except passMu, which serialises reconcile (Run's and DrainWait's).
	onMove       func(reason string)
	moveMu       sync.Mutex
	moveTally    map[string]int // groups handed over by reason since start, for the line Shutdown logs: a counter on a pod that exits is lost
	drainPerPass int
	drainCap     time.Duration
	drainSince   time.Time
	drainDrove   map[string]bool // groups seen with an open drive since the drain began
	heldGroups   int             // groups held after the last lead pass
	drainPassed  bool            // a draining lead pass has run, so heldGroups says what the drain left
	passMu       sync.Mutex

	// jitter spreads the ticks by up to +-jitter in lead mode, so pods do not race for the same free
	// groups; onSelfFence is told when this pod stopped everything because its renewals failed past
	// the local deadline.
	jitter      time.Duration
	onSelfFence func()
	// onRenew is told the outcome of every renew attempt (scope "vehicle" or "group"; outcome ok, lost, timeout, error).
	onRenew func(scope, outcome string)
	// onLeadPass is told how long each lead-mode pass took in the database (LeadGroups and GroupVehicles), however it ended.
	onLeadPass func(time.Duration)
	// fencedThisPass makes one self-fence event count once, whichever path finds it first (reconcile's own deadline check or the
	// group pass). Reset at the start of each reconcile.
	fencedThisPass bool
	// leadRequested is set from RIVOLT_GROUP_LEAD (CheckLeadMode): the operator asked for lead mode, so a coordinator that would
	// quietly run the old per-vehicle mode instead is an error, not a fallback.
	leadRequested bool

	// acquiredAt is when each vehicle was acquired and has not yet shown a frame; frameAt says when the
	// newest frame for a vehicle arrived; onFrame is told the seconds from acquire to that frame (the
	// flag-on bar: release to first streamed frame <= 12 s). Guarded by mu.
	acquiredAt map[string]time.Time
	frameAt    func(vehicleID string) time.Time
	onFrame    func(seconds float64, active bool)
	// The hand-off measurement (SetHandoffObserver): priorRel[vid] is when the previous holder released the vehicle's group, kept until its
	// first frame here. Guarded by mu.
	priorWait    map[string]time.Duration
	kindOf       func(vehicleID string) string
	onHandoff    func(reason string, wait time.Duration, hasWait bool)
	onStop       func(seconds float64)
	onHandoffGap func(seconds float64, state string)
	// unstreamed[vehicleID] is when the current episode's last
	// re-subscribe was fired. Guarded by mu.
	unstreamed map[string]time.Time
	now        func() time.Time

	// lastRenew is when a renew last succeeded (set at construction, so a fresh
	// coordinator is not fenced at once). A failed renew keeps the leases until
	// they could have expired.
	lastRenew time.Time
}

// unstreamedRetry bounds how often reconcile re-fires onAcquire for a
// vehicle that stays unsubscribed (a monitor that can't start for it
// would otherwise be poked every tick).
const unstreamedRetry = 5 * time.Minute

// storeAPI is the slice of *Store the Coordinator actually uses.
// Pulled out so tests can supply an in-memory fake without standing
// up Postgres.
type storeAPI interface {
	Acquire(ctx context.Context, vehicleID string) (bool, error)
	Renew(ctx context.Context) ([]string, error)
	Release(ctx context.Context, vehicleID string) error
	ReleaseAll(ctx context.Context) (int, error)
}

// groupRenewer is the optional part of a store that writes group leases (M1 of the
// single-owner design). The real Store has it; the fakes in unit tests need not.
type groupRenewer interface {
	RenewGroups(ctx context.Context) (GroupResult, error)
}

// splitFinder is the optional part of a store that can find users split across
// pods. The real Store has it; the fakes in unit tests need not.
type splitFinder interface {
	SplitVehicles(ctx context.Context) ([]string, error)
}

// handoffWait bounds how long healing waits for a released vehicle's
// subscription to stop before it gives the lease up.
const handoffWait = 5 * time.Second

// NewCoordinator builds a coordinator. onAcquire/onRelease must be
// non-nil; the rest are optional (logger defaults to slog.Default,
// onCountChange and reconcile-tuning to sane defaults).
func NewCoordinator(
	store *Store,
	vehicles func(ctx context.Context) ([]string, error),
	onAcquire, onRelease func(vehicleID string),
	logger *slog.Logger,
) *Coordinator {
	c := newCoordinator(store, vehicles, onAcquire, onRelease, logger, store.tickInterval())
	if store.GroupLeading() {
		c.jitter = groupTickJitter
	}
	return c
}

func newCoordinator(
	store storeAPI,
	vehicles func(ctx context.Context) ([]string, error),
	onAcquire, onRelease func(vehicleID string),
	logger *slog.Logger,
	reconcileInterval time.Duration,
) *Coordinator {
	if logger == nil {
		logger = slog.Default()
	}
	return &Coordinator{
		lastRenew:         time.Now(),
		store:             store,
		log:               logger,
		vehicles:          vehicles,
		onAcquire:         onAcquire,
		onRelease:         onRelease,
		reconcileInterval: reconcileInterval,
		trigger:           make(chan struct{}, 1),
		owned:             make(map[string]struct{}),
		unstreamed:        make(map[string]time.Time),
		now:               time.Now,
	}
}

// TriggerReconcile asks the Run loop to reconcile on its next
// scheduling pass instead of waiting for the next tick. Safe to
// call concurrently and from any goroutine; multiple calls coalesce
// into a single reconcile (the channel is cap-1, send is
// non-blocking).
//
// Used at startup: RefreshVehicleInfo's success goroutine calls
// this so the first set of vehicles claims its leases within
// milliseconds of the REST reply, instead of waiting up to a full
// reconcileInterval.
func (c *Coordinator) TriggerReconcile() {
	if c == nil {
		return
	}
	select {
	case c.trigger <- struct{}{}:
	default:
	}
}

// SetReconcileObserver wires a callback that hears what started each reconcile pass. Safe to call before Run.
func (c *Coordinator) SetReconcileObserver(fn func(trigger string)) { c.onReconcile = fn }

func (c *Coordinator) noteReconcile(trigger string) {
	if c.onReconcile != nil {
		c.onReconcile(trigger)
	}
}

// SetCountObserver wires a callback that fires after every reconcile
// with the current number of leases owned. Safe to call before Run.
func (c *Coordinator) SetCountObserver(fn func(count int)) {
	c.onCountChange = fn
}

// SetStreamingCheck wires the "is this pod subscribed to the vehicle"
// probe that lets reconcile heal a lease held without a subscription.
// Safe to call before Run.
func (c *Coordinator) SetStreamingCheck(fn func(vehicleID string) bool) {
	c.streaming = fn
}

// Activity is what a vehicle is doing, for the lead-mode shed choice (design 4.7).
type Activity int

const (
	// ActivityIdle is a vehicle asleep (or with no state yet): moving its group costs nothing.
	ActivityIdle Activity = iota
	// ActivityAwake is awake with no open session.
	ActivityAwake
	// ActivityBusy has an open drive or charge: its group is never shed (prod gate d), and a group
	// change under it is followed, not handed over.
	ActivityBusy
)

// SetQuietShedObserver wires the counter of sheds the quiet rule alone caused. Safe to call before Run.
func (c *Coordinator) SetQuietShedObserver(fn func()) { c.onQuietShed = fn }

// SetActivityCheck wires the per-vehicle activity probe the lead-mode shed uses, and an optional
// observer of each shed decision. Without it the shed takes the store's default (highest id).
// Safe to call before Run.
func (c *Coordinator) SetActivityCheck(fn func(vehicleID string) Activity, onShed func(choice string)) {
	c.activity, c.onShed = fn, onShed
}

// SetUnstreamedObserver wires a callback fired once per episode of a
// lease held without a subscription (the metric). Safe to call before
// Run.
func (c *Coordinator) SetUnstreamedObserver(fn func(vehicleID string)) {
	c.onUnstreamed = fn
}

// SetUnstreamedGauge reports how many vehicles this pod holds without a subscription, after every check. Set before Run.
func (c *Coordinator) SetUnstreamedGauge(fn func(n int)) {
	c.unstreamedGauge = fn
}

// healUnstreamed re-fires onAcquire for every owned vehicle this pod
// isn't subscribed to (see streaming). Runs after renew/reap, before
// acquisition, so a vehicle acquired this tick isn't judged before its
// subscription had a chance to start.
func (c *Coordinator) healUnstreamed() {
	if c.streaming == nil || c.isClosing() {
		return
	}
	c.mu.Lock()
	owned := make([]string, 0, len(c.owned))
	for vid := range c.owned {
		owned = append(owned, vid)
	}
	c.mu.Unlock()
	now := c.now()
	for _, vid := range owned {
		if c.streaming(vid) {
			c.mu.Lock()
			_, was := c.unstreamed[vid]
			delete(c.unstreamed, vid)
			c.mu.Unlock()
			if was {
				c.log.Info("lease streaming again", "vehicle", vid)
			}
			continue
		}
		c.mu.Lock()
		last, inEpisode := c.unstreamed[vid]
		due := !inEpisode || now.Sub(last) >= unstreamedRetry
		if due {
			c.unstreamed[vid] = now
		}
		c.mu.Unlock()
		if !inEpisode {
			c.log.Warn("lease held, not streaming; resubscribing", "vehicle", vid)
			if c.onUnstreamed != nil {
				c.onUnstreamed(vid)
			}
		}
		if due && !c.isClosing() {
			c.onAcquire(vid)
		}
	}
	c.pruneUnstreamed()
}

// pruneUnstreamed ends the episodes of vehicles no longer owned (an
// episode ends with the lease too) and reports the count.
func (c *Coordinator) pruneUnstreamed() {
	c.mu.Lock()
	for vid := range c.unstreamed {
		if _, ok := c.owned[vid]; !ok {
			delete(c.unstreamed, vid)
		}
	}
	n := len(c.unstreamed)
	c.mu.Unlock()
	if c.unstreamedGauge != nil {
		c.unstreamedGauge(n)
	}
}

// SetAuthoritative wires the existence source used to reap orphan
// leases — vehicles whose backing row was deleted while a lease
// lingered (subscription_leases has no FK to users, so a deleted
// tenant's leases survive the cascade). Without it those leases are
// renewed forever and the owning pod's recorder keeps failing FK
// inserts. Safe to call before Run.
func (c *Coordinator) SetAuthoritative(fn func(ctx context.Context) ([]string, error)) {
	c.authoritative = fn
}

// Run blocks until ctx is cancelled, reconciling leases on every
// tick. Returns ctx.Err() so callers can distinguish a clean shutdown
// from an unexpected exit.
//
// Reconciles once immediately so a freshly-started pod doesn't wait
// reconcileInterval before claiming any vehicles.
func (c *Coordinator) Run(ctx context.Context) error {
	if err := c.leadModeProblem(); err != nil {
		return err
	}
	c.runSignal(ctx)
	c.noteReconcile("start")
	c.reconcile(ctx)

	t := time.NewTimer(c.nextTick())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			started := time.Now()
			c.noteReconcile("tick")
			c.reconcile(ctx)
			// The next tick is counted from this one's start, so a slow pass does not stretch the gap.
			next := c.nextTick() - time.Since(started)
			if next < 0 {
				next = 0
			}
			t.Reset(next)
		case <-c.trigger:
			if c.signalled.Swap(false) {
				c.noteReconcile("signal")
			} else {
				c.noteReconcile("other")
			}
			c.reconcile(ctx)
		}
	}
}

// ErrLeadModeInactive: lead mode was requested but this coordinator would not lead.
var ErrLeadModeInactive = errors.New("leases: lead mode was requested (RIVOLT_GROUP_LEAD=1) but the lease store is not leading; refusing to run the old per-vehicle mode in its place")

func (c *Coordinator) leadModeProblem() error {
	if !c.leadRequested {
		return nil
	}
	if gl, ok := c.store.(groupLeader); !ok || !gl.GroupLeading() {
		return ErrLeadModeInactive
	}
	return nil
}

// CheckLeadMode records whether the operator asked for lead mode and returns ErrLeadModeInactive if so but the store would not lead:
// the lead pass skips a store that is not a lead-mode store without a word, and a pod that believes it is in lead mode while it runs
// the old mode is the worst state to be in. main refuses to start on the error; Run returns it too.
func (c *Coordinator) CheckLeadMode(requested bool) error {
	c.leadRequested = requested
	return c.leadModeProblem()
}

// nextTick is the reconcile interval, plus or minus the jitter in lead mode.
func (c *Coordinator) nextTick() time.Duration {
	if c.jitter <= 0 {
		return c.reconcileInterval
	}
	return c.reconcileInterval + time.Duration(rand.Int63n(int64(2*c.jitter))) - c.jitter
}

// leaseTTL is the lease lifetime the loop was built for: it renews every TTL/4.
func (c *Coordinator) leaseTTL() time.Duration { return c.reconcileInterval * 4 }

// pastFence reports whether the last good renew is so old that the leases may
// have expired (and been taken by a peer): a TTL since it, less one tick.
//
// In lead mode the deadline is the group one (Store.LocalDeadline: TTL - 10 s = 20 s), counted from
// when the last good vehicle renew was SENT, so vehicle leases and group leases stop on the same
// rule, always before the DB expiry. Ticks start every 5 s +- 1 s and a pass is bounded at 3.5 s,
// so the fence trips between 20 s and 26 s after the send, never later.
func (c *Coordinator) pastFence() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	after := c.leaseTTL() - c.reconcileInterval
	if ld, ok := c.store.(interface{ LocalDeadline() time.Duration }); ok && c.jitter > 0 {
		after = ld.LocalDeadline()
	}
	return c.now().Sub(c.lastRenew) >= after
}

// renewOutcome names how a renew ended.
func renewOutcome(err error, lost bool) string {
	switch {
	case err == nil && lost:
		return "lost"
	case err == nil:
		return "ok"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	return "error"
}

func (c *Coordinator) noteRenew(scope string, err error, lost bool) {
	if c.onRenew != nil {
		c.onRenew(scope, renewOutcome(err, lost))
	}
}

func (c *Coordinator) noteLeadPass(start time.Time) {
	if c.onLeadPass != nil {
		c.onLeadPass(time.Since(start))
	}
}

// noteSelfFence counts a self-fence event (the pod stopped everything because its renews failed past the deadline) once per
// reconcile pass: the vehicle path and the group path can both find the same event.
func (c *Coordinator) noteSelfFence() {
	c.mu.Lock()
	again := c.fencedThisPass
	c.fencedThisPass = true
	c.mu.Unlock()
	if !again && c.onSelfFence != nil {
		c.onSelfFence()
	}
}

// fenceAll gives up every lease the coordinator thinks it holds: it can no longer
// show they are still its own. It reports how many it gave up.
func (c *Coordinator) fenceAll() int {
	c.mu.Lock()
	lost := make([]string, 0, len(c.owned))
	for vid := range c.owned {
		lost = append(lost, vid)
	}
	c.owned = make(map[string]struct{})
	c.mu.Unlock()
	for _, vid := range lost {
		c.log.Warn("lease fenced: renewals have failed for a whole TTL", "vehicle", vid)
		c.onRelease(vid)
	}
	// healUnstreamed doesn't run while renewals fail, so end the episodes here:
	// a fenced pod holds nothing, and its gauge must not keep a stale count.
	c.pruneUnstreamed()
	return len(lost)
}

// reconcile is one tick of the loop. It (1) renews everything we
// already own, (2) tries to acquire any vehicle from the cluster set
// we don't yet own, (3) fires acquire/release callbacks for the diff.
//
// Errors in any individual step are logged and swallowed — this is a
// best-effort coordination layer; a transient Postgres blip should
// not crash every pod. The next tick will reconcile.
func (c *Coordinator) reconcile(ctx context.Context) {
	c.passMu.Lock()
	defer c.passMu.Unlock()
	if c.isClosing() {
		return
	}
	budget := c.reconcileInterval / 2
	if c.jitter > 0 {
		budget = groupPassBudget // the whole pass, so a slow one never overruns the 5 s tick
	}
	rctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	c.mu.Lock()
	c.fencedThisPass = false
	c.mu.Unlock()

	// Renew first. Any vehicle missing from the renew result is one
	// we lost (someone stole it because we let the TTL lapse, or it
	// was deleted). Fire the release callback for those.
	renewSentAt := c.now() // the deadline counts from when the renew was sent, not from when it returned
	if c.jitter > 0 && c.pastFence() {
		// Lead mode: do not wait for a renew that may hang to find out the leases ran out.
		// The subscriptions stopped here are restarted by the normal acquire path (the vehicle loop
		// below, then healUnstreamed) once the renews work again: a row still valid keeps its epoch.
		c.log.Warn("lease renewals stopped working for the local deadline: stopping every subscription")
		if c.fenceAll() > 0 {
			c.noteSelfFence()
		}
	}
	stillOwned, err := c.store.Renew(rctx)
	if err != nil {
		c.noteRenew("vehicle", err, false)
		// A renew that failed says nothing about who owns what: the database blipped
		// or the call timed out. Dropping every subscription here would stop all the
		// recording for one bad second. Keep what we hold; only once the leases could
		// have run out (a TTL since the last renew that worked, less one tick) are
		// they no longer ours to act on, and then self-fence.
		c.log.Warn("lease renew failed", "err", err.Error())
		if c.pastFence() {
			if c.fenceAll() > 0 {
				c.noteSelfFence()
			}
		}
		c.fireCount()
		return
	}
	c.mu.Lock()
	c.lastRenew = renewSentAt
	c.mu.Unlock()

	stillOwnedSet := make(map[string]struct{}, len(stillOwned))
	for _, vid := range stillOwned {
		stillOwnedSet[vid] = struct{}{}
	}

	// Diff: anything in c.owned that isn't in stillOwnedSet was lost.
	c.mu.Lock()
	lost := make([]string, 0)
	for vid := range c.owned {
		if _, ok := stillOwnedSet[vid]; !ok {
			lost = append(lost, vid)
		}
	}
	c.owned = stillOwnedSet
	c.mu.Unlock()
	c.noteRenew("vehicle", nil, len(lost) > 0)
	for _, vid := range lost {
		c.log.Info("lease lost", "vehicle", vid)
		c.onRelease(vid)
	}

	// Reap orphans: leases we still hold whose backing vehicle row is
	// gone. Renew (keyed on pod_id, not on whether the vehicle exists)
	// keeps renewing them, so without this a deleted vehicle's lease
	// lives forever and the owning pod's recorder spams FK-violation
	// inserts. Only runs when an authoritative existence source is
	// wired, and never on a query error — reaping on a transient DB
	// blip would tear down every live subscription. `live` also gates
	// acquisition below so a self-referential vehicle source can't
	// re-acquire what we just released.
	var live map[string]struct{}
	if c.authoritative != nil {
		ids, aerr := c.authoritative(rctx)
		if aerr != nil {
			c.log.Warn("lease authoritative list failed; skipping orphan reap", "err", aerr.Error())
		} else {
			live = make(map[string]struct{}, len(ids))
			for _, id := range ids {
				live[id] = struct{}{}
			}
			c.mu.Lock()
			orphans := make([]string, 0)
			for vid := range c.owned {
				if _, ok := live[vid]; !ok {
					orphans = append(orphans, vid)
				}
			}
			c.mu.Unlock()
			for _, vid := range orphans {
				if rerr := c.store.Release(rctx, vid); rerr != nil {
					c.log.Warn("orphan lease release failed", "vehicle", vid, "err", rerr.Error())
					continue
				}
				c.mu.Lock()
				delete(c.owned, vid)
				c.mu.Unlock()
				c.log.Info("orphan lease reaped (vehicle no longer exists)", "vehicle", vid)
				c.onRelease(vid)
			}
		}
	}

	c.healSplitUsers(rctx)

	// Lead mode: the group lease decides which vehicles this pod may acquire.
	lead := c.leadGroups(rctx)

	c.healUnstreamed()

	// Pull the cluster's vehicle set and try to acquire anything we
	// don't already own.
	vehicles, err := c.vehicles(rctx)
	if err != nil {
		c.log.Warn("lease vehicles list failed", "err", err.Error())
		c.fireCount()
		return
	}

	for _, vid := range vehicles {
		if c.isClosing() {
			break
		}
		if live != nil {
			if _, ok := live[vid]; !ok {
				// Candidate surfaced by the monitor/leases source with no
				// backing vehicles row. It can't be subscribed anyway
				// (owner resolution needs the row), and leasing it would
				// only recreate an orphan — skip.
				continue
			}
		}
		if lead != nil && !lead.allows(vid) {
			continue
		}
		c.mu.Lock()
		_, alreadyOwned := c.owned[vid]
		c.mu.Unlock()
		if alreadyOwned {
			continue
		}
		got, err := c.store.Acquire(rctx, vid)
		if err != nil {
			c.log.Warn("lease acquire failed", "vehicle", vid, "err", err.Error())
			continue
		}
		if got {
			c.mu.Lock()
			closing := c.closing
			if !closing {
				c.owned[vid] = struct{}{}
			}
			c.mu.Unlock()
			if closing {
				// Shutdown began while this acquire ran: give it straight back.
				_ = c.store.Release(rctx, vid)
				break
			}
			c.log.Info("lease acquired", "vehicle", vid)
			c.markAcquired(vid)
			c.onAcquire(vid)
		}
	}

	if lead == nil {
		c.renewGroups(rctx)
	}
	c.observeFrames()
	c.fireCount()
}

// SetFrameObserver wires the acquire-to-first-frame measurement: frameAt is when the newest frame for
// a vehicle arrived on this pod (zero when none), observe is told the seconds from acquire to it.
func (c *Coordinator) SetFrameObserver(frameAt func(vehicleID string) time.Time, observe func(seconds float64, active bool)) {
	c.frameAt, c.onFrame = frameAt, observe
}

// SetHandoffObserver wires the whole hand-off measurement. onHandoff is told the reason (ReasonDrain, ReasonExpired, ReasonRebalance,
// ReasonOther) for every vehicle this pod takes from another holder, and for a release the wait: the time the group sat free between the
// previous holder's release and this acquire, both on the database's clock (what a released-group signal shrinks). onGap is told, at the
// first frame, the wait plus the time from this acquire to that frame (this pod's clock): two same-clock parts, never a difference between
// two machines' clocks. The old pod's stop before its release is not in it (SetStopObserver). The state is driving, charging or idle, from
// kindOf ("drive", "charge" or ""). Needs SetFrameObserver for the frame times.
func (c *Coordinator) SetHandoffObserver(kindOf func(vehicleID string) string, onHandoff func(reason string, wait time.Duration, hasWait bool), onGap func(seconds float64, state string)) {
	c.kindOf, c.onHandoff, c.onHandoffGap = kindOf, onHandoff, onGap
}

// priorTaker is the part of a store that remembers how a group came free (the lead-mode Store).
type priorTaker interface {
	TakePrior(vehicleID string) (Prior, bool)
}

func (c *Coordinator) markAcquired(vid string) {
	if pt, ok := c.store.(priorTaker); ok && c.onHandoff != nil {
		if p, ok := pt.TakePrior(vid); ok {
			c.onHandoff(p.Reason, p.Wait, p.HasWait)
			if p.HasWait && c.onHandoffGap != nil {
				c.mu.Lock()
				if c.priorWait == nil {
					c.priorWait = map[string]time.Duration{}
				}
				c.priorWait[vid] = p.Wait
				c.mu.Unlock()
			}
		}
	}
	if c.frameAt == nil || c.onFrame == nil {
		return
	}
	c.mu.Lock()
	if c.acquiredAt == nil {
		c.acquiredAt = map[string]time.Time{}
	}
	c.acquiredAt[vid] = c.now()
	c.mu.Unlock()
}

// observeFrames reports, once per acquire, the time to the first frame that arrived after it. The
// frame's own arrival time is used, so the number is exact whatever the tick. A vehicle released
// or still silent after a few minutes is forgotten.
func (c *Coordinator) observeFrames() {
	if c.frameAt == nil || c.onFrame == nil {
		return
	}
	c.mu.Lock()
	pending := make(map[string]time.Time, len(c.acquiredAt))
	for vid, at := range c.acquiredAt {
		pending[vid] = at
	}
	c.mu.Unlock()
	now := c.now()
	for vid, at := range pending {
		c.mu.Lock()
		_, owned := c.owned[vid]
		c.mu.Unlock()
		switch f := c.frameAt(vid); {
		case !owned || now.Sub(at) > 10*time.Minute:
			c.mu.Lock()
			delete(c.acquiredAt, vid)
			delete(c.priorWait, vid)
			c.mu.Unlock()
		case !f.IsZero() && !f.Before(at):
			// Active means an open drive or charge when the first frame is seen (the recorder rehydrates the
			// open session on first contact, so at the acquire itself a new owner has none yet).
			active := c.activity != nil && c.activity(vid) == ActivityBusy
			c.onFrame(f.Sub(at).Seconds(), active)
			c.mu.Lock()
			delete(c.acquiredAt, vid)
			wait, hadWait := c.priorWait[vid]
			delete(c.priorWait, vid)
			c.mu.Unlock()
			if hadWait && c.onHandoffGap != nil {
				state := "idle"
				if c.kindOf != nil {
					switch c.kindOf(vid) {
					case "drive":
						state = "driving"
					case "charge":
						state = "charging"
					}
				}
				c.onHandoffGap(wait.Seconds()+f.Sub(at).Seconds(), state)
			}
		}
	}
}

// groupLeader is the optional part of a store that leads with the group lease (lead mode).
type groupLeader interface {
	GroupLeading() bool
	LeadGroups(ctx context.Context) (GroupLead, error)
	ReleaseGroup(ctx context.Context, group string) error
	GroupVehicles(ctx context.Context) (map[string]string, error)
	// SetVehicleGroups hands the store the vehicle -> group map the pass just read. It is part of the interface, not an optional
	// extra: a lead-mode store without it answers Lost for every vehicle, so a pod that holds every group refuses all of its own
	// writes (the preview bug of Oct 31). A store that lacks it does not compile.
	SetVehicleGroups(vg map[string]string)
}

// The real store is a lead-mode store; this fails the build, not a pass, if it stops being one.
var _ groupLeader = (*Store)(nil)

// leadView is which vehicles the held groups allow this pass.
type leadView struct {
	vehicleGroup map[string]string
	held         map[string]int64
}

func (l *leadView) allows(vid string) bool {
	g, ok := l.vehicleGroup[vid]
	if !ok {
		return false
	}
	_, held := l.held[g]
	return held
}

// leadGroups runs the lead-mode group pass: renew and acquire groups, stop the vehicles of
// groups lost or shed (stop, wait, then release the vehicle lease and, for a shed group, the
// group row). Returns nil when lead mode is off or the pass failed; a failed pass acquires
// nothing and leaves what is held alone.
func (c *Coordinator) leadGroups(ctx context.Context) *leadView {
	gl, ok := c.store.(groupLeader)
	if !ok || !gl.GroupLeading() || c.isClosing() {
		return nil
	}
	dbctx, dbcancel := context.WithTimeout(ctx, groupRenewTimeout)
	defer dbcancel()
	passStart := time.Now()
	res, err := gl.LeadGroups(dbctx)
	c.noteRenew("group", err, err == nil && len(res.Lost) > 0)
	if err != nil {
		c.noteLeadPass(passStart)
		c.log.Warn("group lead pass failed", "err", err.Error())
		if lp, ok := c.store.(interface{ PastLocalDeadline() bool }); ok && lp.PastLocalDeadline() {
			// The renews have failed for longer than the local deadline: the DB row may expire
			// (and a peer take the groups) any moment. Stop every subscription now, before it does.
			if c.onDryRun != nil {
				c.onDryRun("local", 1)
			}
			c.log.Warn("group lease renewals failed past the local deadline: stopping every subscription")
			c.fenceAll()
			if dg, ok := c.store.(interface{ DropGroups() }); ok {
				dg.DropGroups()
			}
			c.noteSelfFence()
		}
		return &leadView{vehicleGroup: map[string]string{}, held: map[string]int64{}}
	}
	vg, err := gl.GroupVehicles(dbctx)
	c.noteLeadPass(passStart)
	if err != nil {
		c.log.Warn("group vehicles failed", "err", err.Error())
		return &leadView{vehicleGroup: map[string]string{}, held: res.Held}
	}
	// Install the vehicle -> group map before anything below acquires or subscribes a vehicle: the fence (Fence, Deadline) looks
	// vehicles up in it, and a vehicle missing from it reads Lost however the group stands. A pass that failed to read the map
	// (above) leaves the last one: tokenLocked still needs the group held and renewed within the local deadline.
	gl.SetVehicleGroups(vg)
	c.followOpenSessions(ctx, gl, vg, res.Held)
	var moveReason map[string]string
	if res.Draining {
		res.Shed, moveReason = c.chooseDrain(res, vg)
	} else {
		res.Shed = c.chooseShed(res, vg)
	}
	c.noteExpired(res)
	// Every owned vehicle whose group this pod does not hold, or is giving up (shed, retired), is
	// stopped, waited for and released, in that order. This covers lost groups, vehicle leases
	// left from M1 or from drift, and the shed and retired groups.
	giving := map[string]bool{}
	for _, g := range res.Shed {
		giving[g] = true
	}
	for _, g := range res.Retire {
		giving[g] = true
	}
	c.mu.Lock()
	var stop []string
	for vid := range c.owned {
		g, known := vg[vid]
		if _, held := res.Held[g]; !known || !held || giving[g] {
			stop = append(stop, vid)
		}
	}
	c.mu.Unlock()
	sort.Strings(stop)
	failed := map[string]bool{}
	for _, vid := range stop {
		c.log.Info("lease released: group not held, or over its share", "vehicle", vid)
		since := time.Now()
		c.onRelease(vid)
		c.waitStopped(ctx, vid, since)
		if rerr := c.store.Release(ctx, vid); rerr != nil {
			c.log.Warn("group lead vehicle release failed", "vehicle", vid, "err", rerr.Error())
			failed[vg[vid]] = true
			continue
		}
		c.mu.Lock()
		delete(c.owned, vid)
		c.mu.Unlock()
	}
	released := false
	for g := range giving {
		if failed[g] {
			continue // a vehicle is still leased: keep the group and retry next pass
		}
		if rerr := gl.ReleaseGroup(ctx, g); rerr != nil {
			c.log.Warn("group release failed", "err", rerr.Error())
			continue
		}
		delete(res.Held, g)
		released = true
		if r := moveReason[g]; r != "" {
			c.noteMove(r) // counted once, when the release went through
		}
	}
	if released {
		c.signalReleased(ctx)
	}
	c.mu.Lock()
	c.heldGroups = len(res.Held)
	c.drainPassed = c.drainPassed || res.Draining
	c.mu.Unlock()
	if c.onGroups != nil {
		c.onGroups(len(res.Held))
	}
	return &leadView{vehicleGroup: vg, held: res.Held}
}

// groupActivity is the busiest activity among the vehicles of each group that this pod runs.
func (c *Coordinator) groupActivity(vg map[string]string) map[string]Activity {
	c.mu.Lock()
	owned := make([]string, 0, len(c.owned))
	for vid := range c.owned {
		owned = append(owned, vid)
	}
	c.mu.Unlock()
	out := map[string]Activity{}
	for _, vid := range owned {
		g, ok := vg[vid]
		if !ok {
			continue
		}
		if a := c.activity(vid); a > out[g] {
			out[g] = a
		}
	}
	return out
}

// chooseShed picks the group to shed this pass from the store's order: never one with an open drive
// or charge, a sleeping one before an awake one, the store's order otherwise. All busy: nothing is
// shed this pass (the next pass looks again).
func (c *Coordinator) chooseShed(res GroupLead, vg map[string]string) []string {
	if c.activity == nil || len(res.Shed) == 0 {
		return res.Shed
	}
	order := res.ShedOrder
	if len(order) == 0 {
		order = res.Shed
	}
	act := c.groupActivity(vg)
	best, bestAct := "", ActivityBusy
	for _, g := range order {
		if a := act[g]; a < bestAct {
			best, bestAct = g, a
			if a == ActivityIdle {
				break
			}
		}
	}
	// The choices are metrics.LeaseShedChoices (pre-created at 0 for the deferral alert); keep them in step.
	// A shed the quiet rule alone asks for is counted apart: its deferral is not what that alert is about.
	if res.ShedQuiet {
		if best == "" {
			return nil
		}
		if c.onQuietShed != nil {
			c.onQuietShed()
		}
		return []string{best}
	}
	choice := map[Activity]string{ActivityIdle: "idle", ActivityAwake: "awake", ActivityBusy: "deferred"}[bestAct]
	if c.onShed != nil {
		c.onShed(choice)
	}
	if best == "" {
		c.log.Info("group shed deferred: every group over the share has an open drive or charge")
		return nil
	}
	return []string{best}
}

// Drain classes, in the order a draining pod hands its groups over (design 2.4): asleep, awake, charging, driving.
const (
	drainIdle = iota
	drainAwake
	drainCharging
	drainDriving
)

// DefaultDrainPerPass is how many groups a draining pod hands over each pass: 8 a 5 s tick is 50 idle groups in about 35 s, under
// the successor's subscribe rate (the 2 moves/s of the design, since a roll drains one pod at a time).
const DefaultDrainPerPass = 8

// SetDrain wires the idle-first drain: perPass groups a pass (<= 0: DefaultDrainPerPass), a group with an open drive waits for the drive
// to end or for wait since the drain began (<= 0: it is never handed over in a pass; shutdown moves it), and onMove is told each group
// handed over with its reason (idle, awake, charging, drive_end, cap, forced, expired). Call before Run.
func (c *Coordinator) SetDrain(perPass int, wait time.Duration, onMove func(reason string)) {
	if perPass <= 0 {
		perPass = DefaultDrainPerPass
	}
	c.drainPerPass, c.drainCap, c.onMove = perPass, wait, onMove
}

// drainClass is what the pod's vehicles in group g are doing: the busiest of them.
func (c *Coordinator) drainClass(g string, vg map[string]string, owned []string) int {
	class := drainIdle
	for _, vid := range owned {
		if vg[vid] != g {
			continue
		}
		switch c.activity(vid) {
		case ActivityBusy:
			k := ""
			if c.kindOf != nil {
				k = c.kindOf(vid)
			}
			if k == "charge" {
				class = max(class, drainCharging)
			} else {
				class = max(class, drainDriving) // a drive, or a session of unknown kind: the careful reading
			}
		case ActivityAwake:
			class = max(class, drainAwake)
		}
	}
	return class
}

// chooseDrain picks the groups a draining pod hands over this pass: up to drainPerPass, asleep first, then awake, then charging, then
// (only once the cap has passed) driving. It is worked out afresh every pass, so a group whose drive starts while it waits is skipped
// until the drive ends. The second result is the reason to count for each group once its release goes through.
func (c *Coordinator) chooseDrain(res GroupLead, vg map[string]string) ([]string, map[string]string) {
	if c.activity == nil || len(res.Held) == 0 {
		return nil, nil // nothing tells the groups apart: shutdown hands them over
	}
	now := c.now()
	c.mu.Lock()
	if c.drainSince.IsZero() {
		c.drainSince = now
	}
	capped := c.drainCap > 0 && now.Sub(c.drainSince) >= c.drainCap
	if c.drainDrove == nil {
		c.drainDrove = map[string]bool{}
	}
	owned := make([]string, 0, len(c.owned))
	for vid := range c.owned {
		owned = append(owned, vid)
	}
	c.mu.Unlock()
	type cand struct {
		g     string
		class int
	}
	var cands []cand
	for g := range res.Held {
		cands = append(cands, cand{g, c.drainClass(g, vg, owned)})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].class != cands[j].class {
			return cands[i].class < cands[j].class
		}
		return cands[i].g < cands[j].g
	})
	per := c.drainPerPass
	if per <= 0 {
		per = DefaultDrainPerPass
	}
	var out []string
	reason := map[string]string{}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range cands {
		if k.class == drainDriving {
			c.drainDrove[k.g] = true
		}
	}
	for _, k := range cands {
		if len(out) >= per {
			break
		}
		r := ""
		switch {
		case k.class == drainDriving && !capped:
			continue
		case k.class == drainDriving:
			r = "cap"
		case c.drainDrove[k.g]:
			r = "drive_end"
		case k.class == drainCharging:
			r = "charging"
		case k.class == drainAwake:
			r = "awake"
		default:
			r = "idle"
		}
		out = append(out, k.g)
		reason[k.g] = r
	}
	return out, reason
}

// noteExpired counts the groups this pod lost to expiry (a peer took them), not the ones it retired itself.
func (c *Coordinator) noteExpired(res GroupLead) {
	if len(res.Lost) == 0 {
		return
	}
	retired := map[string]bool{}
	for _, g := range res.Retire {
		retired[g] = true
	}
	for _, g := range res.Lost {
		if !retired[g] {
			c.noteMove("expired")
		}
	}
}

// DrainWait waits, from a draining pod's shutdown, until it holds no group or the drive-wait cap (SetDrain) has passed since the drain
// began. It runs no pass of its own: Run keeps ticking (its context outlives SIGTERM until this returns), so the pod makes one pass a
// tick, not two, and hands over at most the per-pass count. Without a cap, or in the old per-vehicle mode, it returns at once and
// Shutdown hands everything over as before. ctx bounds the wait (the pod's grace period).
func (c *Coordinator) DrainWait(ctx context.Context) {
	gl, ok := c.store.(groupLeader)
	if !ok || !gl.GroupLeading() || c.drainCap <= 0 {
		return
	}
	c.MarkDraining(ctx)
	c.TriggerReconcile() // the first drain pass now, not at the next tick
	tick := c.reconcileInterval
	poll := min(max(tick/4, 10*time.Millisecond), time.Second)
	started := c.now()
	for {
		c.mu.Lock()
		held, since, passed := c.heldGroups, c.drainSince, c.drainPassed
		c.mu.Unlock()
		if passed && held == 0 {
			c.log.Info("drain: no group left")
			return
		}
		if since.IsZero() {
			since = started // no drain pass has hand-picked groups yet: count from here
		}
		if c.now().Sub(since) >= c.drainCap+2*tick {
			c.log.Warn("drain: cap reached with groups left; shutdown hands them over", "groups", held)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(poll):
		}
	}
}

// groupAcquirer is the optional part of a lead-mode store that takes given groups outside the share.
type groupAcquirer interface {
	AcquireGroups(ctx context.Context, groups []string) (map[string]int64, error)
}

// followOpenSessions keeps a vehicle with an open drive or charge on this pod when its group changed
// under it (a shared vehicle re-keyed or split the group, so the vehicle now maps to a group this pod
// does not hold): the new group is taken outside the fair share if it is free, instead of the
// vehicle being stopped mid-session. A group another pod holds, or one that is no longer a
// candidate (the session was removed), cannot be followed; that vehicle stops as before.
func (c *Coordinator) followOpenSessions(ctx context.Context, gl groupLeader, vg map[string]string, held map[string]int64) {
	ga, ok := gl.(groupAcquirer)
	if !ok || c.activity == nil {
		return
	}
	c.mu.Lock()
	owned := make([]string, 0, len(c.owned))
	for vid := range c.owned {
		owned = append(owned, vid)
	}
	c.mu.Unlock()
	want := map[string]bool{}
	for _, vid := range owned {
		g, known := vg[vid]
		if _, h := held[g]; !known || h {
			continue
		}
		if c.activity(vid) == ActivityBusy {
			want[g] = true
		}
	}
	if len(want) == 0 {
		return
	}
	groups := make([]string, 0, len(want))
	for g := range want {
		groups = append(groups, g)
	}
	sort.Strings(groups)
	got, err := ga.AcquireGroups(ctx, groups)
	if err != nil {
		c.log.Warn("group acquire for an open session failed", "err", err.Error())
		return
	}
	for g, e := range got {
		held[g] = e
		c.log.Info("group followed: a vehicle with an open session moved to it", "group", g)
	}
}

// SetSelfFenceObserver wires the callback fired when the pod stops everything because its group
// lease renewals failed past the local deadline. Optional.
func (c *Coordinator) SetSelfFenceObserver(fn func()) { c.onSelfFence = fn }

// SetRenewObserver wires the callback told every renew attempt's outcome (scope "vehicle" or "group"; ok, lost, timeout, error).
// Call before Run.
func (c *Coordinator) SetRenewObserver(fn func(scope, outcome string)) { c.onRenew = fn }

// SetLeadPassObserver wires the callback told the duration of every lead-mode pass's database work (the renew, acquire and vehicle-group reads).
func (c *Coordinator) SetLeadPassObserver(fn func(time.Duration)) { c.onLeadPass = fn }

// SetGroupObserver wires the metrics for the group leases: held is told the number
// of groups this pod holds after every pass, dryRun the number of tokens that
// would have been refused. Optional.
func (c *Coordinator) SetGroupObserver(held func(n int), dryRun func(source string, n int)) {
	c.onGroups, c.onDryRun = held, dryRun
}

// renewGroups writes the group leases next to the vehicle leases. Nothing acts on
// them in M1: a failure is logged and the next tick tries again.
func (c *Coordinator) renewGroups(ctx context.Context) {
	gr, ok := c.store.(groupRenewer)
	if !ok || c.isClosing() {
		return
	}
	res, err := gr.RenewGroups(ctx)
	if err != nil {
		c.log.Warn("group lease renew failed", "err", err.Error())
		// Renewals failing past the local deadline: a guarded write would be refused here with no
		// database call (counted, nothing acts on it in M1).
		if lp, ok := c.store.(interface{ PastLocalDeadline() bool }); ok && c.onDryRun != nil && lp.PastLocalDeadline() {
			c.onDryRun("local", 1)
		}
		return
	}
	for _, g := range res.DryRunRejected {
		c.log.Warn("group lease token would be refused (dry run)", "group", g)
	}
	if c.onGroups != nil {
		c.onGroups(res.Held)
	}
	if c.onDryRun != nil && len(res.DryRunRejected) > 0 {
		c.onDryRun("db", len(res.DryRunRejected))
	}
}

// healSplitUsers gives up the vehicles of a user that is also held by a pod with
// a lower id (see Store.SplitVehicles), so a split left by a rollout, or by the
// old per-vehicle rule, converges onto one pod. The order matters: stop the
// subscription first (onRelease), wait a bounded moment for it to actually stop,
// and only then release the lease. Releasing first would let the other pod dial
// while this connection is still up, the very collision this removes.
func (c *Coordinator) healSplitUsers(ctx context.Context) {
	if c.isClosing() {
		return
	}
	sf, ok := c.store.(splitFinder)
	if !ok {
		return
	}
	split, err := sf.SplitVehicles(ctx)
	if err != nil {
		c.log.Warn("lease split check failed", "err", err.Error())
		return
	}
	for _, vid := range split {
		c.mu.Lock()
		_, mine := c.owned[vid]
		c.mu.Unlock()
		if !mine {
			continue
		}
		c.log.Info("lease released: the user's other vehicles are held by a lower pod id", "vehicle", vid)
		since := time.Now()
		c.onRelease(vid)
		c.waitStopped(ctx, vid, since)
		if rerr := c.store.Release(ctx, vid); rerr != nil {
			c.log.Warn("split lease release failed", "vehicle", vid, "err", rerr.Error())
			continue
		}
		c.mu.Lock()
		delete(c.owned, vid)
		c.mu.Unlock()
	}
}

// waitStopped waits, up to handoffWait, until the streaming check says this pod
// no longer subscribes to vid. Without a check there is nothing to wait on.
func (c *Coordinator) waitStopped(ctx context.Context, vid string, since time.Time) {
	if c.streaming == nil {
		return
	}
	deadline := time.Now().Add(handoffWait)
	for c.streaming(vid) && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
	c.noteStopped(vid, since)
}

// SetStopObserver wires the old owner's half of a hand-off: observe is told, for each vehicle this pod stops streaming to give it up, the
// seconds from the stop being asked for to the subscription being gone (a vehicle still streaming at the 5 s limit is not reported).
func (c *Coordinator) SetStopObserver(observe func(seconds float64)) { c.onStop = observe }

func (c *Coordinator) noteStopped(vid string, since time.Time) {
	if c.onStop == nil || (c.streaming != nil && c.streaming(vid)) {
		return
	}
	c.onStop(time.Since(since).Seconds())
}

func (c *Coordinator) fireCount() {
	if c.onCountChange == nil {
		return
	}
	c.mu.Lock()
	n := len(c.owned)
	c.mu.Unlock()
	c.onCountChange(n)
}

// Shutdown drops every lease this pod owns and fires onRelease for
// each, stopping the subscriptions first. Used from the SIGTERM hook so a planned pod restart hands
// vehicles to surviving pods immediately. Best-effort with a
// caller-supplied (timeout-bound) context — if Postgres is
// unreachable the leases will still age out via the TTL.
func (c *Coordinator) Shutdown(ctx context.Context) {
	c.MarkDraining(ctx) // in case the preStop hook did not run
	c.mu.Lock()
	c.closing = true
	forced := c.heldGroups
	owned := make([]string, 0, len(c.owned))
	for vid := range c.owned {
		owned = append(owned, vid)
	}
	c.mu.Unlock()
	for i := 0; i < forced; i++ {
		c.noteMove("forced") // what the drain did not hand over, shutdown moves now
	}

	// Stop the subscriptions first, wait (bounded) until they have stopped, and only
	// then give the leases up. Releasing first lets a peer dial a vehicle while this
	// pod's WebSocket for it is still up: the collision the lease healing avoids.
	since := time.Now()
	for _, vid := range owned {
		c.onRelease(vid)
	}
	c.waitAllStopped(ctx, owned, since)

	c.mu.Lock()
	c.owned = make(map[string]struct{})
	c.mu.Unlock()
	if n, err := c.store.ReleaseAll(ctx); err != nil {
		c.log.Warn("lease release-all failed", "err", err.Error())
	} else {
		c.log.Info("lease release-all", "count", n)
	}
	c.signalReleased(ctx) // the peers acquire now, not at their next tick
	c.fireCount()
	c.logMoves()
}

// noteMove tells onMove a group was handed over and keeps the tally logMoves prints.
func (c *Coordinator) noteMove(reason string) {
	c.moveMu.Lock()
	if c.moveTally == nil {
		c.moveTally = map[string]int{}
	}
	c.moveTally[reason]++
	c.moveMu.Unlock()
	if c.onMove != nil {
		c.onMove(reason)
	}
}

// logMoves writes one line with the groups this pod handed over, by reason. rivolt_ingest_moves_total counts the same, but a pod that
// exits loses the counts since its last scrape, so the totals of a rollout could not be added up from the metric. Counts only: no
// vehicle, group or user.
func (c *Coordinator) logMoves() {
	c.moveMu.Lock()
	t := make(map[string]int, len(c.moveTally)) // copied under the lock: a reconcile still in flight can write the tally
	for k, v := range c.moveTally {
		t[k] = v
	}
	c.moveMu.Unlock()
	if len(t) == 0 {
		return
	}
	c.log.Info("drain: groups handed over",
		"idle", t["idle"], "awake", t["awake"], "charging", t["charging"], "drive_end", t["drive_end"],
		"cap", t["cap"], "forced", t["forced"], "expired", t["expired"])
}

// MarkDraining stops this pod taking leases and tells its peers (lease_pods.draining), so they
// leave it out of the fair share and the newest generation. It keeps renewing what it holds
// until Shutdown releases it. Safe to call more than once. A failure is logged: the pod still
// drains locally and the registration is repeated on the next pass.
func (c *Coordinator) MarkDraining(ctx context.Context) {
	if d, ok := c.store.(interface {
		MarkDraining(ctx context.Context) error
	}); ok {
		if err := d.MarkDraining(ctx); err != nil {
			c.log.Warn("mark draining failed", "err", err.Error())
		}
	}
}

func (c *Coordinator) isClosing() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closing
}

// waitAllStopped waits until none of vids is streaming, for at most handoffWait
// and at most two thirds of what is left of ctx, so ReleaseAll always keeps time
// to run. Without a streaming check there is nothing to wait on.
func (c *Coordinator) waitAllStopped(ctx context.Context, vids []string, since time.Time) {
	if c.streaming == nil || len(vids) == 0 {
		return
	}
	limit := handoffWait
	if dl, ok := ctx.Deadline(); ok {
		if share := time.Until(dl) * 2 / 3; share < limit {
			limit = share
		}
	}
	deadline := time.Now().Add(limit)
	pending := append([]string(nil), vids...)
	for {
		still := pending[:0]
		for _, vid := range pending {
			if c.streaming(vid) {
				still = append(still, vid)
			} else if c.onStop != nil {
				c.onStop(time.Since(since).Seconds())
			}
		}
		pending = still
		if len(pending) == 0 {
			return
		}
		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(25 * time.Millisecond):
		}
	}
	c.log.Warn("lease shutdown: subscriptions still running; releasing anyway", "waited", limit.String())
}
