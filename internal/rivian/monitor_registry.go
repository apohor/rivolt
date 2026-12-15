package rivian

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/charges"
	"github.com/apohor/rivolt/internal/drives"
	"github.com/apohor/rivolt/internal/fence"
	"github.com/apohor/rivolt/internal/fleetbucket"
	"github.com/apohor/rivolt/internal/recordgate"
	"github.com/apohor/rivolt/internal/samples"
	"github.com/apohor/rivolt/internal/settings"
)

// MonitorRegistry holds one *StateMonitor per user. Each monitor
// is wired to that user's *LiveClient and that user's per-user
// data-plane stores (drives/charges/samples/settings), so the
// recorder writes land under the correct user_id without any
// global "current user" assumption.
//
// Lifecycle:
//   - Start(ctx, uid) is idempotent. It builds and starts a monitor
//     on first call for that uid, no-ops on later calls.
//   - Stop(uid) cancels that user's monitor ctx and removes the
//     entry. Used on logout / explicit reauth-required transitions.
//   - For(uid) returns the monitor (or nil if not started). Request
//     handlers use this for /api/state, /api/live-session, etc.
//   - EnsureSubscribed/Unsubscribe route by rivian_vehicle_id →
//     vehicle owner uid → that user's monitor. The lease
//     coordinator stays user-agnostic; this registry resolves
//     ownership at dispatch time.
//   - AllVehicleInfo unions every monitor's known vehicles so the
//     coordinator's vehicleSource sees one flat set.
//
// The registry records for live accounts and for replay accounts
// (RIVIAN_CLIENT=replay, source-fed monitors). Mock and stub paths
// don't have a recorder.
type MonitorRegistry struct {
	pool           *sql.DB
	accounts       AccountRegistry
	drives         *drives.Factory
	charges        *charges.Factory
	samples        *samples.Factory
	settings       *settings.Factory
	elevation      ElevationLookup
	fenceMu        sync.RWMutex // guards fenceSrc, onFenced and requireFence; monitors read them on every guarded write
	fenceSrc       fence.Source
	requireFence   bool
	started        bool // a monitor has been built: setters called after this reach only monitors built later
	lateWirings    int
	onScheduleRead func(outcome string)
	onInfoDeferred func()
	onRollout      func(event, kind, source string)
	// wanted are subscriptions EnsureSubscribed could not start because the owner has no monitor yet
	// (vehicle -> owner); Start runs them when the owner's monitor comes up, so a lease acquired before
	// the monitor does not wait for the next lease tick to stream. Guarded by mu.
	wanted             map[string]uuid.UUID
	onFenced           func(kind string)
	routeFiller        RouteFiller
	liveStateStore     func(uid uuid.UUID) LiveStateStore
	accessMarker       AccessMarker
	markerMu           sync.RWMutex // guards accessMarker, which is read after boot
	driveCloseHook     func(uid uuid.UUID) DriveCloseHook
	extraDriveClose    []func(uid uuid.UUID) DriveCloseHook
	chargeCloseHook    func(uid uuid.UUID) ChargeCloseHook
	extraChargeClose   []func(uid uuid.UUID) ChargeCloseHook
	navDecodeFor       func(uid uuid.UUID) func() bool
	batteryCapacityFor func(uid uuid.UUID) func(ctx context.Context, vehicleID string, kwh float64)
	vehicleInfoFor     func(uid uuid.UUID) func(context.Context, []Vehicle)
	vehicleInfoLoadFor func(uid uuid.UUID) func(context.Context) ([]Vehicle, error)
	dcfcPriceFor       func(uid uuid.UUID) DCFCPriceLookup
	dcfcDetectFor      func(uid uuid.UUID) DCFCDetector
	dcfcEstimateFor    func(uid uuid.UUID) DCFCEstimator
	rehydrate          func(ctx context.Context, uid uuid.UUID) bool
	sleepSafe          func(vehicleID string) bool
	sleepObserver      SleepObserver
	wakeSafety         func(vehicleID string) WakeSafety
	logger             *slog.Logger
	// stagger is shared by every monitor the registry creates: the whole
	// process spaces its first WebSocket connects, not each user on their own.
	stagger *Stagger
	// takeoverLimiter paces the Rivian calls of a takeover (RIVOLT_TAKEOVER_LIMIT); nil: unpaced, as before.
	takeoverLimiter *fleetbucket.Bucket

	mu       sync.RWMutex
	monitors map[uuid.UUID]*monitorEntry
	parent   context.Context //nolint:containedctx // outer ctx for spawned monitors
}

type monitorEntry struct {
	monitor *StateMonitor
	cancel  context.CancelFunc
}

// NewMonitorRegistry constructs a registry. Start(ctx, uid) is what
// actually launches per-user monitors; the parent ctx passed there
// (typically the server ctx) bounds every monitor's lifetime.
func NewMonitorRegistry(
	pool *sql.DB,
	accounts AccountRegistry,
	drivesF *drives.Factory,
	chargesF *charges.Factory,
	samplesF *samples.Factory,
	settingsF *settings.Factory,
	logger *slog.Logger,
) *MonitorRegistry {
	if logger == nil {
		logger = slog.Default()
	}
	return &MonitorRegistry{
		pool:     pool,
		accounts: accounts,
		drives:   drivesF,
		charges:  chargesF,
		samples:  samplesF,
		settings: settingsF,
		logger:   logger,
		stagger:  NewStagger(defaultStaggerInterval),
		monitors: make(map[uuid.UUID]*monitorEntry),
	}
}

// SetParent records the outer ctx all per-user monitors derive
// their lifetime from. Must be called once at boot before Start.
// SetFence wires the group-lease fence into every monitor the registry builds (see
// StateMonitor.SetFence). Call before monitors start.
//
// Monitors do not keep a copy: each gets registryFence, which reads the source installed here at the moment of every check, so
// this reaches monitors the boot hydrate sweep already started (main installs the lease store after that sweep).
func (r *MonitorRegistry) SetFence(src fence.Source, onFenced func(kind string)) {
	r.fenceMu.Lock()
	r.fenceSrc, r.onFenced = src, onFenced
	r.fenceMu.Unlock()
}

// RequireFence says lead mode is on: until SetFence installs a source, every group reads as Lost (a write is refused, a Rivian
// call is not made) instead of Off (unfenced). Call it before any monitor starts, in the same breath as the registry is built.
func (r *MonitorRegistry) RequireFence(on bool) {
	r.fenceMu.Lock()
	r.requireFence = on
	r.fenceMu.Unlock()
}

// registryFence is the fence source every registry-built monitor has: the registry's current one, else Lost when lead mode
// requires a fence that is not installed yet, else Off.
type registryFence struct{ r *MonitorRegistry }

func (f registryFence) Fence(vehicleID string) (fence.Token, fence.State) {
	f.r.fenceMu.RLock()
	src, require := f.r.fenceSrc, f.r.requireFence
	f.r.fenceMu.RUnlock()
	if src != nil {
		return src.Fence(vehicleID)
	}
	if require {
		return fence.Token{}, fence.Lost
	}
	return fence.Token{}, fence.Off
}

// Deadline forwards the installed source's local lease deadline for the vehicle (rivianCtx bounds every Rivian call by it, so after a
// pause the request's context is already done). No source, or one without deadlines: none. Without this method registryFence would
// hide the installed source's Deadliner from the type assertion in rivianCtx and the bound would silently vanish.
func (f registryFence) Deadline(vehicleID string) (time.Time, bool) {
	f.r.fenceMu.RLock()
	src := f.r.fenceSrc
	f.r.fenceMu.RUnlock()
	if d, ok := src.(fence.Deadliner); ok {
		return d.Deadline(vehicleID)
	}
	return time.Time{}, false
}

// registryFence must offer everything a monitor probes its fence source for (rivianCtx asks for fence.Deadliner).
var (
	_ fence.Source    = registryFence{}
	_ fence.Deadliner = registryFence{}
)

// fenced forwards a refused write to the counter installed now.
func (r *MonitorRegistry) fenced(kind string) {
	r.fenceMu.RLock()
	fn := r.onFenced
	r.fenceMu.RUnlock()
	if fn != nil {
		fn(kind)
	}
}

// wiring is called by every setter that monitors copy when they are built (not the forwarders above and below, which reach running
// monitors). A call after the first monitor was built reaches only monitors built later: the ones the boot hydrate sweep already
// started keep what they had. That is logged as an error and counted, because it is a wiring-order bug, not a runtime condition.
// r.mu must be held.
func (r *MonitorRegistry) wiring(setter string) {
	if !r.started {
		return
	}
	r.lateWirings++
	r.logger.Error("monitor registry: set after monitors started; the monitors already running keep the old value", "setter", setter)
}

// LateWirings counts setters called after the first monitor was built.
func (r *MonitorRegistry) LateWirings() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lateWirings
}

func (r *MonitorRegistry) SetParent(ctx context.Context) {
	r.mu.Lock()
	r.wiring("SetParent")
	r.parent = ctx
	r.mu.Unlock()
}

// SetElevationLookup wires an optional elevation resolver shared
// across every per-user monitor the registry spawns. Safe to call at
// boot before any Start, idempotent thereafter (the resolver itself
// is stateless w.r.t. user identity -- altitude is a pure function
// of lat/lon, not a per-user query).
func (r *MonitorRegistry) SetElevationLookup(e ElevationLookup) {
	r.mu.Lock()
	r.wiring("SetElevationLookup")
	r.elevation = e
	r.mu.Unlock()
}

// SetRouteFiller wires the optional GPS-gap fill backend shared
// across every per-user monitor. Stateless w.r.t. user identity, so
// one client serves all users.
func (r *MonitorRegistry) SetRouteFiller(rf RouteFiller) {
	r.mu.Lock()
	r.wiring("SetRouteFiller")
	r.routeFiller = rf
	r.mu.Unlock()
}

// SetAccessMarker wires the marker every new monitor gets (see AccessMarker). Safe to call at boot before any Start.
func (r *MonitorRegistry) SetAccessMarker(am AccessMarker) {
	r.markerMu.Lock()
	r.accessMarker = am
	r.markerMu.Unlock()
}

// registryMarker is the marker every registry-built monitor has: it reads the registry's current one on each call, so the lease store
// installed after the boot sweep started its monitors is still used (like registryFence).
type registryMarker struct{ r *MonitorRegistry }

func (k registryMarker) MarkAccessRefused(ctx context.Context, vehicleID string, refused bool) error {
	k.r.markerMu.RLock()
	am := k.r.accessMarker
	k.r.markerMu.RUnlock()
	if am == nil {
		return nil
	}
	return am.MarkAccessRefused(ctx, vehicleID, refused)
}

// SetLiveStateStoreFactory wires a per-user LiveStateStore factory.
// On each new monitor spawn, factory(uid) is called and the result
// (may be nil) is handed to the StateMonitor so the recorder can
// rehydrate / persist its in-flight session accumulators across pod
// restarts and lease handoffs. Safe to call at boot before any Start.
func (r *MonitorRegistry) SetLiveStateStoreFactory(factory func(uid uuid.UUID) LiveStateStore) {
	r.mu.Lock()
	r.wiring("SetLiveStateStoreFactory")
	r.liveStateStore = factory
	r.mu.Unlock()
}

// SetNavDecodeGateFactory wires the per-user live_destination gate: each new
// monitor gets factory(uid) as its navigation decode gate. Nil or a nil
// result leaves decoding off (frames are counted only).
func (r *MonitorRegistry) SetNavDecodeGateFactory(factory func(uid uuid.UUID) func() bool) {
	r.mu.Lock()
	r.wiring("SetNavDecodeGateFactory")
	r.navDecodeFor = factory
	r.mu.Unlock()
}

// SetBatteryCapacityHookFactory wires a per-user write-through hook
// for the live-reported usable pack capacity. Each new monitor gets
// factory(uid) and installs it via SetBatteryCapacityHook; the hook
// runs whenever Rivian's vehicleState.batteryCapacity changes for
// one of the user's vehicles. Typically wires through to a SQL
// UPDATE on vehicles.pack_kwh so a future restart sees the right
// nameplate without having to wait for another live observation.
func (r *MonitorRegistry) SetBatteryCapacityHookFactory(factory func(uid uuid.UUID) func(ctx context.Context, vehicleID string, kwh float64)) {
	r.mu.Lock()
	r.wiring("SetBatteryCapacityHookFactory")
	r.batteryCapacityFor = factory
	r.mu.Unlock()
}

// SetVehicleInfoHookFactory wires the per-user persister for the vehicle
// metadata (trim, image, pack guess) each monitor fetches in
// RefreshVehicleInfo.
func (r *MonitorRegistry) SetVehicleInfoHookFactory(factory func(uid uuid.UUID) func(context.Context, []Vehicle)) {
	r.mu.Lock()
	r.wiring("SetVehicleInfoHookFactory")
	r.vehicleInfoFor = factory
	r.mu.Unlock()
}

// SetVehicleInfoLoaderFactory wires the per-user reader of the stored vehicle info (Postgres, no Rivian call) each monitor hydrates its
// vehicle info cache from (StateMonitor.hydrateVehicleInfo).
func (r *MonitorRegistry) SetVehicleInfoLoaderFactory(factory func(uid uuid.UUID) func(context.Context) ([]Vehicle, error)) {
	r.mu.Lock()
	r.wiring("SetVehicleInfoLoaderFactory")
	r.vehicleInfoLoadFor = factory
	r.mu.Unlock()
}

// SetDriveCloseHookFactory wires a per-user DriveCloseHook factory.
// On each new monitor spawn, factory(uid) is called and the result
// (may be nil) is handed to the StateMonitor so the recorder can
// run async post-close enrichment (e.g. weather fetch) as drives
// are recorded — instead of deferring to a manual SPA backfill.
// Safe to call at boot before any Start.
func (r *MonitorRegistry) SetDriveCloseHookFactory(factory func(uid uuid.UUID) DriveCloseHook) {
	r.mu.Lock()
	r.wiring("SetDriveCloseHookFactory")
	r.driveCloseHook = factory
	r.mu.Unlock()
}

// SetDCFCDetectorFactory wires per-user fast-charge network detection
// (on only where the dcfc_auto_network flag covers the user; the
// detector itself says when it's off). Safe to call at boot before any
// Start.
func (r *MonitorRegistry) SetDCFCDetectorFactory(factory func(uid uuid.UUID) DCFCDetector) {
	r.mu.Lock()
	r.wiring("SetDCFCDetectorFactory")
	r.dcfcDetectFor = factory
	r.mu.Unlock()
}

// SetDCFCEstimatorFactory wires the per-user typical-price fallback for
// fast charges the user has no rate for. Live recorder only. Safe to call
// at boot before any Start.
func (r *MonitorRegistry) SetDCFCEstimatorFactory(factory func(uid uuid.UUID) DCFCEstimator) {
	r.mu.Lock()
	r.wiring("SetDCFCEstimatorFactory")
	r.dcfcEstimateFor = factory
	r.mu.Unlock()
}

// SetDCFCPriceLookupFactory wires a per-user fast-charge pricer (the
// user's network memberships pick the rate). Safe to call at boot
// before any Start.
func (r *MonitorRegistry) SetDCFCPriceLookupFactory(factory func(uid uuid.UUID) DCFCPriceLookup) {
	r.mu.Lock()
	r.wiring("SetDCFCPriceLookupFactory")
	r.dcfcPriceFor = factory
	r.mu.Unlock()
}

// SetSessionRehydrator wires a callback that loads a user's persisted
// Rivian session from shared storage and restores it into their cached
// per-pod client, returning true when the client ends up authenticated.
// The lease coordinator can hand this pod a vehicle whose owner signed
// in on a peer pod, so the cached client here predates the session and
// reports "not authenticated" — the monitor would then wait on
// AuthReady forever and record nothing. EnsureSubscribed calls this to
// self-heal without waiting for a pod restart's boot hydrate. Returns
// false (and the subscribe stays a no-op) when no session is stored.
func (r *MonitorRegistry) SetSessionRehydrator(fn func(ctx context.Context, uid uuid.UUID) bool) {
	r.mu.Lock()
	r.wiring("SetSessionRehydrator")
	r.rehydrate = fn
	r.mu.Unlock()
}

// SetChargeCloseHookFactory mirrors SetDriveCloseHookFactory for
// charge sessions. Used to fire per-user notifications and similar
// side-effects on charge close.
func (r *MonitorRegistry) SetChargeCloseHookFactory(factory func(uid uuid.UUID) ChargeCloseHook) {
	r.mu.Lock()
	r.wiring("SetChargeCloseHookFactory")
	r.chargeCloseHook = factory
	r.mu.Unlock()
}

// AddDriveCloseHookFactory registers a further drive-close side effect next to
// the one SetDriveCloseHookFactory holds (weather), the way
// AddChargeCloseHookFactory does for charges. Every registered hook runs, in
// order registered, for each close.
func (r *MonitorRegistry) AddDriveCloseHookFactory(factory func(uid uuid.UUID) DriveCloseHook) {
	r.mu.Lock()
	r.wiring("AddDriveCloseHookFactory")
	r.extraDriveClose = append(r.extraDriveClose, factory)
	r.mu.Unlock()
}

// AddChargeCloseHookFactory registers a further charge-close side effect
// next to the one SetChargeCloseHookFactory holds (push notifications), so
// independent features can each react to a closed charge. Every registered
// hook runs, in order registered, for each close.
func (r *MonitorRegistry) AddChargeCloseHookFactory(factory func(uid uuid.UUID) ChargeCloseHook) {
	r.mu.Lock()
	r.wiring("AddChargeCloseHookFactory")
	r.extraChargeClose = append(r.extraChargeClose, factory)
	r.mu.Unlock()
}

// Start launches a monitor for uid if one is not already running.
// Returns the monitor (existing or new). Returns nil when the account
// is neither a LiveClient nor an authenticated FrameSource (mock/stub
// paths shouldn't be calling Start; this is a defensive guard).
func (r *MonitorRegistry) Start(ctx context.Context, uid uuid.UUID) *StateMonitor {
	if uid == uuid.Nil {
		return nil
	}
	r.mu.RLock()
	if e, ok := r.monitors[uid]; ok {
		r.mu.RUnlock()
		return e.monitor
	}
	parent := r.parent
	r.mu.RUnlock()
	if parent == nil {
		// SetParent wasn't called — caller should have wired the
		// server ctx at boot. Fall back to the passed-in ctx so we
		// don't silently break, but log loudly.
		r.logger.Warn("monitor registry: SetParent not called; using request ctx as parent")
		parent = ctx
	}

	// A live account gets a WS-subscribing monitor; an authenticated
	// FrameSource account (RIVIAN_CLIENT=replay) gets a source-fed one
	// with no Rivian client at all.
	acct := r.accounts.For(uid)
	lc := liveClientFromAccount(acct)
	src, isSource := acct.(FrameSource)
	if lc == nil && (!isSource || !acct.Authenticated()) {
		// User has no live session yet (or registry is mock/stub).
		// Login flow will call Start again once Login completes.
		return nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.monitors[uid]; ok {
		return e.monitor
	}

	r.started = true
	mctx, cancel := context.WithCancel(parent)
	var mon *StateMonitor
	if lc != nil {
		mon = NewStateMonitor(lc, r.logger.With("user_id", uid.String()))
	} else {
		var vehicles []Vehicle
		if c, ok := acct.(Client); ok {
			vehicles, _ = c.Vehicles(mctx)
		}
		mon = NewSourceMonitor(src, vehicles, r.logger.With("user_id", uid.String()))
	}
	mon.SetStagger(r.stagger)
	mon.SetTakeoverLimiter(r.takeoverLimiter)
	mon.SetFence(registryFence{r}, r.fenced)
	mon.SetScheduleObserver(r.scheduleObserver())
	mon.SetVehicleInfoDeferredObserver(r.infoDeferredObserver())
	mon.SetRolloutObserver(r.rolloutObserver())
	mon.SetStores(
		r.samples.For(uid),
		r.drives.For(uid),
		r.charges.For(uid),
	)
	if r.elevation != nil {
		mon.SetElevationLookup(r.elevation)
	}
	if r.routeFiller != nil {
		mon.SetRouteFiller(r.routeFiller)
	}
	mon.SetAccessMarker(registryMarker{r})
	if r.liveStateStore != nil {
		if s := r.liveStateStore(uid); s != nil {
			mon.SetLiveStateStore(s)
		}
	}
	{
		var hooks []DriveCloseHook
		if r.driveCloseHook != nil {
			if h := r.driveCloseHook(uid); h != nil {
				hooks = append(hooks, h)
			}
		}
		for _, f := range r.extraDriveClose {
			if h := f(uid); h != nil {
				hooks = append(hooks, h)
			}
		}
		if h := composeDriveClose(hooks); h != nil {
			mon.SetDriveCloseHook(h)
		}
	}
	{
		var hooks []ChargeCloseHook
		if r.chargeCloseHook != nil {
			if h := r.chargeCloseHook(uid); h != nil {
				hooks = append(hooks, h)
			}
		}
		for _, f := range r.extraChargeClose {
			if h := f(uid); h != nil {
				hooks = append(hooks, h)
			}
		}
		if h := composeChargeClose(hooks); h != nil {
			mon.SetChargeCloseHook(h)
		}
	}
	if r.vehicleInfoFor != nil {
		if h := r.vehicleInfoFor(uid); h != nil {
			mon.SetVehicleInfoHook(h)
		}
	}
	if r.vehicleInfoLoadFor != nil {
		if f := r.vehicleInfoLoadFor(uid); f != nil {
			mon.SetVehicleInfoLoader(f)
		}
	}
	if r.navDecodeFor != nil {
		mon.SetNavDecodeGate(r.navDecodeFor(uid))
	}
	if r.batteryCapacityFor != nil {
		if h := r.batteryCapacityFor(uid); h != nil {
			mon.SetBatteryCapacityHook(h)
		}
	}
	if r.settings != nil {
		ss := r.settings.For(uid)
		if ss != nil {
			mon.SetPriceLookup(func() (float64, string) {
				cfg, err := settings.GetChargingConfig(mctx, ss)
				if err != nil {
					return 0, ""
				}
				return cfg.HomePricePerKWh, cfg.HomeCurrency
			})
			mon.SetHomeLookup(func() (float64, float64, bool) {
				h, err := settings.GetHomeLocation(mctx, ss)
				if err != nil || !h.Set {
					return 0, 0, false
				}
				return h.Latitude, h.Longitude, true
			})
		}
	}
	if r.dcfcPriceFor != nil {
		if fn := r.dcfcPriceFor(uid); fn != nil {
			mon.SetDCFCPriceLookup(fn)
		}
	}
	if r.dcfcDetectFor != nil {
		if fn := r.dcfcDetectFor(uid); fn != nil {
			mon.SetDCFCDetector(fn)
		}
	}
	if r.dcfcEstimateFor != nil {
		if fn := r.dcfcEstimateFor(uid); fn != nil {
			mon.SetDCFCEstimator(fn)
		}
	}
	mon.SetSleepSafe(r.sleepSafe)
	mon.SetSleepObserver(r.sleepObserver)
	mon.SetWakeSafety(r.wakeSafety)
	mon.Start(mctx)
	r.monitors[uid] = &monitorEntry{monitor: mon, cancel: cancel}
	r.logger.Info("monitor registry: started", "user_id", uid.String())
	r.runWanted(uid, mon)
	return mon
}

// SetSleepSafe installs the per-vehicle sleep-safe check handed to
// every monitor started afterwards (see StateMonitor.sleepGate).
func (r *MonitorRegistry) SetSleepSafe(fn func(vehicleID string) bool) {
	r.mu.Lock()
	r.wiring("SetSleepSafe")
	r.sleepSafe = fn
	r.mu.Unlock()
}

// SetWakeSafety installs the wake-safety switch lookup handed to every
// monitor started afterwards (see wake_safety.go).
func (r *MonitorRegistry) SetWakeSafety(fn func(vehicleID string) WakeSafety) {
	r.mu.Lock()
	r.wiring("SetWakeSafety")
	r.wakeSafety = fn
	r.mu.Unlock()
}

// SetSleepObserver installs the sleep metrics hook handed to every
// monitor started afterwards.
func (r *MonitorRegistry) SetSleepObserver(o SleepObserver) {
	r.mu.Lock()
	r.wiring("SetSleepObserver")
	r.sleepObserver = o
	r.mu.Unlock()
}

// Stop tears down the monitor for uid. Idempotent.
func (r *MonitorRegistry) Stop(uid uuid.UUID) {
	r.mu.Lock()
	// A subscription waiting for this user's monitor goes with the user (a deleted or signed-out
	// account): it must not start if a monitor for the same id ever came back. Cleared even when no
	// monitor was running, which is exactly the case a waiting subscription is in.
	for vid, u := range r.wanted {
		if u == uid {
			delete(r.wanted, vid)
		}
	}
	e, ok := r.monitors[uid]
	if ok {
		delete(r.monitors, uid)
	}
	r.mu.Unlock()
	if !ok {
		return
	}
	e.cancel()
	r.logger.Info("monitor registry: stopped", "user_id", uid.String())
}

// For returns the monitor for uid, or nil if not started. Safe for
// concurrent reads.
func (r *MonitorRegistry) For(uid uuid.UUID) *StateMonitor {
	if uid == uuid.Nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if e, ok := r.monitors[uid]; ok {
		return e.monitor
	}
	return nil
}

// AllVehicleInfo unions every running monitor's vehicle set. Used
// by the lease coordinator's vehicleSource so it sees one flat
// list across all users.
func (r *MonitorRegistry) AllVehicleInfo() []Vehicle {
	r.mu.RLock()
	mons := make([]*StateMonitor, 0, len(r.monitors))
	for _, e := range r.monitors {
		mons = append(mons, e.monitor)
	}
	r.mu.RUnlock()
	var out []Vehicle
	for _, m := range mons {
		out = append(out, m.AllVehicleInfo()...)
	}
	return out
}

// EnsureSubscribed routes the rivian_vehicle_id to the owning
// user's monitor. Owner is resolved via vehicles.user_id; if the
// owner isn't tracked (no monitor running for that uid) the call
// is a no-op with a debug log — the lease will get re-evaluated
// once the owner signs in.
func (r *MonitorRegistry) EnsureSubscribed(rivianVehicleID string) {
	if rivianVehicleID == "" {
		return
	}
	uid, err := r.ownerOf(rivianVehicleID)
	if err != nil {
		r.logger.Warn("monitor registry: owner lookup failed",
			"rivian_vehicle_id", rivianVehicleID, "err", err.Error())
		return
	}
	r.ensureOwned(rivianVehicleID, uid)
}

// ensureOwned subscribes the vehicle on uid's monitor, starting the monitor from the stored session when there is none.
func (r *MonitorRegistry) ensureOwned(rivianVehicleID string, uid uuid.UUID) {
	mon := r.For(uid)
	if mon != nil && r.clientReplaced(uid, mon) {
		// The account registry dropped this user's client (a lost group wipes it, single-owner M4-5) and built a new one since the monitor
		// started. The monitor still holds the wiped client, which nothing ever signs in again: every subscription on it parks at "awaiting
		// auth" for good (Nov 24: 10 of 11 vehicles recorded nothing for 6 h). Stop it and start one on the current client below.
		r.logger.Warn("monitor registry: monitor holds a replaced client; restarting it", "user_id", uid.String())
		r.Stop(uid)
		mon = nil
	}
	if mon == nil {
		// We were handed this vehicle's lease but have no monitor for
		// its owner — they signed in on a peer pod, so our cached
		// client predates their session. Rehydrate it from shared
		// storage and start monitoring locally. If nothing is stored
		// the owner truly isn't signed in anywhere; stay a no-op and
		// let the lease re-evaluate once they do.
		r.mu.RLock()
		rehydrate, parent := r.rehydrate, r.parent
		r.mu.RUnlock()
		if rehydrate == nil || parent == nil || !rehydrate(parent, uid) {
			r.want(rivianVehicleID, uid)
			r.logger.Debug("monitor registry: no monitor for owner; subscribe when it starts",
				"rivian_vehicle_id", rivianVehicleID, "user_id", uid.String())
			return
		}
		mon = r.Start(parent, uid)
		if mon == nil {
			r.want(rivianVehicleID, uid)
			r.logger.Debug("monitor registry: lazy start yielded no monitor; subscribe when it starts",
				"rivian_vehicle_id", rivianVehicleID, "user_id", uid.String())
			return
		}
		r.logger.Info("monitor registry: rehydrated owner session and started monitor",
			"rivian_vehicle_id", rivianVehicleID, "user_id", uid.String())
	}
	mon.EnsureSubscribed(rivianVehicleID)
}

// clientReplaced reports whether the account registry now holds a different live client for uid than the one mon was built on. A user
// this pod does not hold, or an account that is not a live client, is not a replacement.
func (r *MonitorRegistry) clientReplaced(uid uuid.UUID, mon *StateMonitor) bool {
	if r.accounts == nil || mon == nil || mon.client == nil {
		return false
	}
	cur := liveClientFromAccount(r.accounts.For(uid))
	return cur != nil && cur != mon.client
}

// SetScheduleObserver wires the schedule-read outcome counter into every monitor the registry builds, those already running
// included: they call through the registry, they do not keep a copy. (They used to: the boot hydrate sweep starts the monitors
// before main installs the counter, so on prod every boot-started monitor kept none and the counter read 0 beside real reads.)
func (r *MonitorRegistry) SetScheduleObserver(fn func(outcome string)) {
	r.mu.Lock()
	r.onScheduleRead = fn
	r.mu.Unlock()
}

// scheduleObserver is what a monitor gets: a forwarder that reads the registry's current observer at the moment of each read.
func (r *MonitorRegistry) scheduleObserver() func(outcome string) {
	return func(outcome string) {
		r.mu.Lock()
		fn := r.onScheduleRead
		r.mu.Unlock()
		if fn != nil {
			fn(outcome)
		}
	}
}

// SetVehicleInfoDeferredObserver wires the deferred-write counter into every monitor (see SetScheduleObserver).
func (r *MonitorRegistry) SetVehicleInfoDeferredObserver(fn func()) {
	r.mu.Lock()
	r.onInfoDeferred = fn
	r.mu.Unlock()
}

func (r *MonitorRegistry) infoDeferredObserver() func() {
	return func() {
		r.mu.Lock()
		fn := r.onInfoDeferred
		r.mu.Unlock()
		if fn != nil {
			fn()
		}
	}
}

// SetRolloutObserver wires the takeover counters into every monitor, those already running included (see SetScheduleObserver).
func (r *MonitorRegistry) SetRolloutObserver(fn func(event, kind, source string)) {
	r.mu.Lock()
	r.onRollout = fn
	r.mu.Unlock()
}

func (r *MonitorRegistry) rolloutObserver() func(event, kind, source string) {
	return func(event, kind, source string) {
		r.mu.Lock()
		fn := r.onRollout
		r.mu.Unlock()
		if fn != nil {
			fn(event, kind, source)
		}
	}
}

// want remembers a subscription that could not start yet (no monitor for its owner).
func (r *MonitorRegistry) want(vehicleID string, uid uuid.UUID) {
	r.mu.Lock()
	if r.wanted == nil {
		r.wanted = map[string]uuid.UUID{}
	}
	r.wanted[vehicleID] = uid
	r.mu.Unlock()
}

// runWanted starts the remembered subscriptions of uid, whose monitor has just come up. Called with
// r.mu held (from Start).
func (r *MonitorRegistry) runWanted(uid uuid.UUID, mon *StateMonitor) {
	for vid, u := range r.wanted {
		if u == uid {
			delete(r.wanted, vid)
			mon.EnsureSubscribed(vid)
			r.logger.Info("monitor registry: started a subscription that was waiting for the owner's monitor", "rivian_vehicle_id", vid)
		}
	}
}

// LatestAt is when the newest frame for the vehicle arrived on any of this pod's monitors, or the
// zero time when none has. The lease coordinator measures acquire-to-first-frame with it.
func (r *MonitorRegistry) LatestAt(vehicleID string) time.Time {
	r.mu.RLock()
	mons := make([]*StateMonitor, 0, len(r.monitors))
	for _, e := range r.monitors {
		mons = append(mons, e.monitor)
	}
	r.mu.RUnlock()
	var newest time.Time
	for _, m := range mons {
		if m == nil {
			continue
		}
		if _, at := m.Latest(vehicleID); at.After(newest) {
			newest = at
		}
	}
	return newest
}

// FirstFrameAt is when the first vehicleState frame of this ownership of the vehicle arrived on any of
// this pod's monitors, or the zero time. The lease coordinator measures acquire-to-first-frame with it.
func (r *MonitorRegistry) FirstFrameAt(vehicleID string) time.Time {
	r.mu.RLock()
	mons := make([]*StateMonitor, 0, len(r.monitors))
	for _, e := range r.monitors {
		mons = append(mons, e.monitor)
	}
	r.mu.RUnlock()
	var first time.Time
	for _, m := range mons {
		if m == nil {
			continue
		}
		if at := m.FirstFrameAt(vehicleID); !at.IsZero() && (first.IsZero() || at.Before(first)) {
			first = at
		}
	}
	return first
}

// authParkedGrace is how long a run may wait for its client to sign in before it stops counting as streaming (one reconcile pass is 5 s,
// plus the jitter): the lease heal and the unstreamed gauge then see it.
const authParkedGrace = 10 * time.Second

// Streaming reports whether this pod runs a subscription for the
// vehicle on any of its monitors (including one parked waiting for
// auth or re-auth). The lease coordinator re-subscribes a leased
// vehicle that isn't streaming (SetStreamingCheck). Any monitor, not
// just the current owner's: if the owner resolution changed (users
// sharing a VIN), the old owner's run still counts, so the heal can't
// start a second subscription beside it. No database lookup: it runs
// inside every reconcile.
func (r *MonitorRegistry) Streaming(rivianVehicleID string) bool {
	r.mu.RLock()
	mons := make([]*StateMonitor, 0, len(r.monitors))
	for _, e := range r.monitors {
		mons = append(mons, e.monitor)
	}
	r.mu.RUnlock()
	for _, m := range mons {
		// A fed run (an account that records a shared vehicle from another account's stream) is not a subscription: it must not
		// hide a vehicle nobody streams from the heal.
		if m != nil && m.Subscribed(rivianVehicleID) && !m.Fed(rivianVehicleID) && !m.ParkedForAuth(rivianVehicleID, authParkedGrace) {
			return true
		}
	}
	return false
}

// SessionActivity reports whether any monitor on this pod has an open drive
// or charge for the vehicle, and whether it is asleep (no monitor with an
// open session, and one whose latest state says sleep). No database lookup:
// the lease coordinator calls it in its pass.
func (r *MonitorRegistry) SessionActivity(rivianVehicleID string) (open, asleep bool) {
	r.mu.RLock()
	mons := make([]*StateMonitor, 0, len(r.monitors))
	for _, e := range r.monitors {
		mons = append(mons, e.monitor)
	}
	r.mu.RUnlock()
	for _, m := range mons {
		if m == nil {
			continue
		}
		o, a := m.SessionActivity(rivianVehicleID)
		if o {
			return true, false
		}
		asleep = asleep || a
	}
	return false, asleep
}

// SessionKind is the kind of open session ("drive", "charge") any monitor holds for the vehicle, or "". No database lookup.
func (r *MonitorRegistry) SessionKind(rivianVehicleID string) string {
	r.mu.RLock()
	mons := make([]*StateMonitor, 0, len(r.monitors))
	for _, e := range r.monitors {
		mons = append(mons, e.monitor)
	}
	r.mu.RUnlock()
	for _, m := range mons {
		if m == nil {
			continue
		}
		if k := m.SessionKind(rivianVehicleID); k != "" {
			return k
		}
	}
	return ""
}

// Unsubscribe tears the vehicle's subscription down on every monitor
// that runs it, not only its current owner's. After an owner flip (users
// sharing a VIN) the old owner's run is still the one streaming; routing
// by owner cancelled the new owner's (a no-op) and left the old one
// streaming on a pod that no longer holds the lease: a cross-pod
// duplicate. Unsubscribe on a monitor that doesn't run it is a no-op.
// No database lookup.
func (r *MonitorRegistry) Unsubscribe(rivianVehicleID string) {
	if rivianVehicleID == "" {
		return
	}
	r.mu.Lock()
	delete(r.wanted, rivianVehicleID) // no longer ours: do not start it later
	mons := make([]*StateMonitor, 0, len(r.monitors))
	for _, e := range r.monitors {
		mons = append(mons, e.monitor)
	}
	r.mu.Unlock()
	for _, m := range mons {
		if m != nil {
			m.Unsubscribe(rivianVehicleID)
		}
	}
}

// ownerOf resolves rivian_vehicle_id → the user_id whose session
// should drive the subscription. Errors are returned to the caller;
// sql.ErrNoRows means the vehicle is not in the table at all.
//
// A physical Rivian vehicle can end up owned by more than one Rivolt
// account — the classic case is a user who created a second account
// and connected the same car to both (see the onboarding UX work). The
// naive `LIMIT 1` then picked a row by physical order, which could bind
// the subscription to the WRONG account: bruce re-authed on one account
// while the monitor stayed parked under his other, still-needs_reauth
// account, so no telemetry flowed despite a valid session existing.
//
// Resolve deterministically to the owner most able to stream, in order:
// enabled over disabled, not-needing-reauth over needing it, has a
// stored rivian session over none, freshest session, then a stable
// created_at tiebreak. Single-owner vehicles are unaffected.
// ownerLookupTimeout bounds ownerOf's query.
const ownerLookupTimeout = 2 * time.Second

func (r *MonitorRegistry) ownerOf(rivianVehicleID string) (uuid.UUID, error) {
	if r.pool == nil {
		return uuid.Nil, errors.New("no db pool")
	}
	// With the Pro-only model on, an account allowed to record comes before a paused one, so a paused member never owns the stream on their
	// own session while another member is allowed (internal/recordgate).
	allowedFirst := ""
	if g := recordgate.Expr(); g != "" {
		allowedFirst = "(" + g + ") DESC,           -- allowed to record first\n\t\t\t"
	}
	q := `
		SELECT v.user_id
		FROM vehicles v
		JOIN users u ON u.id = v.user_id` + recordgate.Join("v.user_id") + `
		LEFT JOIN user_secrets s
		  ON s.user_id = v.user_id AND s.name = 'rivian.session'
		WHERE v.rivian_vehicle_id = $1
		ORDER BY
			` + allowedFirst + `u.disabled ASC,                    -- enabled accounts first
			(u.needs_reauth = FALSE) DESC,     -- healthy sessions first
			(s.user_id IS NOT NULL) DESC,      -- must have a stored session to stream
			s.updated_at DESC NULLS LAST,      -- freshest re-auth wins
			v.created_at ASC                   -- stable, deterministic tiebreak
		LIMIT 1`
	// Bounded: it runs inside the lease reconcile (acquire, release and
	// the not-streaming heal), and a hung connection there would stall
	// lease renewals until a peer took the vehicles over.
	ctx, cancel := context.WithTimeout(context.Background(), ownerLookupTimeout)
	defer cancel()
	var uid uuid.UUID
	err := r.pool.QueryRowContext(ctx, q, rivianVehicleID).Scan(&uid)
	if err != nil {
		return uuid.Nil, err
	}
	return uid, nil
}

// composeChargeClose runs every hook, in order, for one closed charge. No
// hooks give nil; one is returned as is.
func composeChargeClose(hooks []ChargeCloseHook) ChargeCloseHook {
	switch len(hooks) {
	case 0:
		return nil
	case 1:
		return hooks[0]
	}
	return func(ctx context.Context, c charges.Charge) {
		for _, h := range hooks {
			h(ctx, c)
		}
	}
}

// composeDriveClose runs several drive-close hooks as one, in order.
func composeDriveClose(hooks []DriveCloseHook) DriveCloseHook {
	switch len(hooks) {
	case 0:
		return nil
	case 1:
		return hooks[0]
	}
	return func(ctx context.Context, d drives.Drive) {
		for _, h := range hooks {
			h(ctx, d)
		}
	}
}

// SetTakeoverLimiter wires the shared pacing of takeover calls (zero-impact deploys, G7); nil leaves them unpaced. Call before the first monitor.
func (r *MonitorRegistry) SetTakeoverLimiter(b *fleetbucket.Bucket) {
	r.mu.Lock()
	r.wiring("SetTakeoverLimiter")
	r.takeoverLimiter = b
	r.mu.Unlock()
}

// sharedFeedEvery is how often the registry matches the vehicles this pod streams with the other accounts that hold them.
var sharedFeedEvery = 30 * time.Second

// SharedFeedStates counts, after a pass, the followers of the vehicles this pod streams: "fed" records the vehicle, "checking" waits
// for its first vehicles list, "unlisted" is an account whose Rivian list does not have the vehicle (left alone), and "no_monitor" an
// account whose session could not be started on this pod (it records nothing: the alert's case), "handoff" the accounts of a
// vehicle whose streaming account may not record, in the pass that moves the subscription to one that may.
type SharedFeedStates map[string]int

// RunSharedFeeds runs FeedShared every sharedFeedEvery until ctx ends, handing each pass's states to observe (a gauge; nil: none).
func (r *MonitorRegistry) RunSharedFeeds(ctx context.Context, observe func(SharedFeedStates)) {
	t := time.NewTicker(sharedFeedEvery)
	defer t.Stop()
	for {
		if st := r.FeedShared(ctx); st != nil && observe != nil {
			observe(st)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// sharedHolder is one account that holds a vehicle another account holds too, and may record it (enabled, no re-auth pending, a
// stored session).
type sharedHolder struct {
	vehicle string
	user    uuid.UUID
}

// sharedHolders lists, for every Rivian vehicle id held by more than one account, the accounts that may record it. One query; the
// rivian ids never leave this process.
func (r *MonitorRegistry) sharedHolders(ctx context.Context) ([]sharedHolder, error) {
	if r.pool == nil {
		return nil, errors.New("no db pool")
	}
	// With the Pro-only model on, a paused account is not a holder: it is not recorded as a follower, and a stream running on its session is
	// handed to a member who is allowed (internal/recordgate; docs/PRO_ONLY_MODEL.md section 4).
	q := `
		SELECT v.rivian_vehicle_id, v.user_id
		  FROM vehicles v
		  JOIN users u ON u.id = v.user_id` + recordgate.Join("v.user_id") + `
		  JOIN user_secrets s ON s.user_id = v.user_id AND s.name = 'rivian.session'
		 WHERE NOT u.disabled AND NOT u.needs_reauth` + recordgate.And() + `
		   AND v.rivian_vehicle_id IN (
		       SELECT rivian_vehicle_id FROM vehicles
		        WHERE rivian_vehicle_id <> '' AND rivian_vehicle_id NOT LIKE 'electrafi-%'
		        GROUP BY rivian_vehicle_id HAVING count(DISTINCT user_id) > 1)`
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := r.pool.QueryContext(qctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []sharedHolder
	for rows.Next() {
		var h sharedHolder
		if err := rows.Scan(&h.vehicle, &h.user); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// liveSource is the monitor on this pod that streams the vehicle on its own subscription, with that subscription's context.
func (r *MonitorRegistry) liveSource(rivianVehicleID string) (*StateMonitor, uuid.UUID, context.Context) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for uid, e := range r.monitors {
		if e.monitor == nil {
			continue
		}
		if run := e.monitor.liveRun(rivianVehicleID); run != nil && run.Err() == nil {
			return e.monitor, uid, run
		}
	}
	return nil, uuid.Nil, nil
}

// followerMonitor is uid's monitor, started from the stored session when there is none (as ensureOwned does). nil: the account
// has no usable session on this pod.
func (r *MonitorRegistry) followerMonitor(uid uuid.UUID) *StateMonitor {
	mon := r.For(uid)
	if mon != nil && r.clientReplaced(uid, mon) {
		r.Stop(uid)
		mon = nil
	}
	if mon != nil {
		return mon
	}
	r.mu.RLock()
	rehydrate, parent := r.rehydrate, r.parent
	r.mu.RUnlock()
	if rehydrate == nil || parent == nil || !rehydrate(parent, uid) {
		return nil
	}
	return r.Start(parent, uid)
}

// FeedShared makes every account that holds a vehicle this pod streams record it too (shared_feed.go), and stops the fed runs of
// accounts that may no longer record (disabled, re-auth pending, session gone, vehicle row deleted). Only vehicles streamed here
// are touched: the pod that holds the vehicle's group feeds its followers, and the group lease holds every account that shares it.
func (r *MonitorRegistry) FeedShared(ctx context.Context) SharedFeedStates {
	r.mu.RLock()
	running := len(r.monitors)
	r.mu.RUnlock()
	if running == 0 {
		return SharedFeedStates{}
	}
	holders, err := r.sharedHolders(ctx)
	if err != nil {
		if ctx.Err() == nil {
			r.logger.Warn("monitor registry: shared vehicle lookup failed", "err", err.Error())
		}
		return nil // no pass: the gauge keeps its last value
	}
	may := map[string]map[uuid.UUID]bool{}
	for _, h := range holders {
		if may[h.vehicle] == nil {
			may[h.vehicle] = map[uuid.UUID]bool{}
		}
		may[h.vehicle][h.user] = true
	}

	// Fed runs of accounts that may no longer record the vehicle end here.
	r.mu.RLock()
	type fedRun struct {
		uid uuid.UUID
		mon *StateMonitor
		vid string
	}
	var stale []fedRun
	for uid, e := range r.monitors {
		if e.monitor == nil {
			continue
		}
		for _, vid := range e.monitor.fedVehicles() {
			if !may[vid][uid] {
				stale = append(stale, fedRun{uid, e.monitor, vid})
			}
		}
	}
	r.mu.RUnlock()
	for _, f := range stale {
		r.logger.Info("monitor registry: account may no longer record a shared vehicle; stop its fed run",
			"user_id", f.uid.String(), "rivian_vehicle_id", f.vid)
		f.mon.StopFed(f.vid)
	}

	r.stopPausedStreams(ctx, may)

	states := SharedFeedStates{}
	for vid, users := range may {
		src, srcUID, run := r.liveSource(vid)
		if src == nil {
			continue // not streamed on this pod
		}
		if !users[srcUID] {
			// The streaming account may not record (re-auth pending, disabled, session gone): its run sends nothing, and the heal
			// still counts it as streaming while it waits for re-auth. Hand the subscription to the account ownerOf picks now, a
			// healthy one (users is not empty), whose fed run, if any, gives way to it.
			r.logger.Warn("monitor registry: the account streaming a shared vehicle may not record; moving the subscription",
				"user_id", srcUID.String(), "rivian_vehicle_id", vid)
			states["handoff"] += len(users)
			if src.unsubscribeIf(vid, func() bool { return src.active[vid] != nil && !src.fed[vid] }) {
				r.EnsureSubscribed(vid)
			}
			continue
		}
		for uid := range users {
			if uid == srcUID {
				continue
			}
			mon := r.followerMonitor(uid)
			if mon == nil {
				states["no_monitor"]++
				continue
			}
			mon.noteFollower(vid)
			if mon.liveRun(vid) != nil {
				continue // this account streams the vehicle itself as well
			}
			if listed, known := mon.Listing(vid); known && !listed {
				// Not in this account's Rivian list (a sold truck): no fed run. The list is read again when it is due (once a day),
				// so a vehicle that comes back to the account is picked up.
				states["unlisted"]++
				mon.refreshListing(run, vid)
				continue
			}
			if mon.EnsureFed(vid, src, run) {
				r.logger.Info("monitor registry: account records a shared vehicle from the streaming account's subscription",
					"user_id", uid.String(), "rivian_vehicle_id", vid)
			}
			switch listed, known := mon.Listing(vid); {
			case !known:
				states["checking"]++
			case !listed:
				states["unlisted"]++
			default:
				states["fed"]++
			}
		}
	}
	return states
}

// stopPausedStreams ends the subscription of a vehicle that runs on a paused account's session when no account that is allowed to record it
// can take it over (the shared-vehicle handoff below covers the case where one can): a paused session is not used, whoever else shares
// the truck. May is sharedHolders' answer. Off with the Pro-only model (no gate): returns at once.
func (r *MonitorRegistry) stopPausedStreams(ctx context.Context, may map[string]map[uuid.UUID]bool) {
	if recordgate.Expr() == "" || r.pool == nil {
		return
	}
	type own struct {
		uid uuid.UUID
		mon *StateMonitor
		vid string
	}
	var runs []own
	r.mu.RLock()
	for uid, e := range r.monitors {
		if e.monitor == nil {
			continue
		}
		for _, vid := range e.monitor.ownVehicles() {
			if len(may[vid]) == 0 {
				runs = append(runs, own{uid, e.monitor, vid})
			}
		}
	}
	r.mu.RUnlock()
	if len(runs) == 0 {
		return
	}
	seen := map[uuid.UUID]bool{}
	var uids []uuid.UUID
	for _, o := range runs {
		if !seen[o.uid] {
			seen[o.uid] = true
			uids = append(uids, o.uid)
		}
	}
	paused, err := recordgate.Paused(ctx, r.pool, uids)
	if err != nil {
		if ctx.Err() == nil {
			r.logger.Warn("monitor registry: pause lookup failed; no stream stopped this pass", "err", err.Error())
		}
		return
	}
	isPaused := map[uuid.UUID]bool{}
	for _, u := range paused {
		isPaused[u] = true
	}
	for _, o := range runs {
		if !isPaused[o.uid] {
			continue
		}
		r.logger.Info("monitor registry: the account is paused and no other account can record the vehicle; stop its subscription",
			"user_id", o.uid.String(), "rivian_vehicle_id", o.vid)
		o.mon.unsubscribeIf(o.vid, func() bool { return o.mon.active[o.vid] != nil && !o.mon.fed[o.vid] })
	}
}
