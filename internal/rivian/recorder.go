package rivian

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/apohor/rivolt/internal/bg"
	"github.com/apohor/rivolt/internal/charges"
	"github.com/apohor/rivolt/internal/drives"
	"github.com/apohor/rivolt/internal/fence"
	"github.com/apohor/rivolt/internal/samples"
)

// haversineMeters is the great-circle distance between two lat/lon
// points on a spherical earth. Used by the GPS-gap fill heuristic to
// decide whether the jump from the last good fix to the new one is
// big enough to be worth route-snapping.
func haversineMeters(lat1, lon1, lat2, lon2 float64) float64 {
	const r = 6371000.0
	rad := func(d float64) float64 { return d * math.Pi / 180 }
	dLat := rad(lat2 - lat1)
	dLon := rad(lon2 - lon1)
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(rad(lat1))*math.Cos(rad(lat2))*
			math.Sin(dLon/2)*math.Sin(dLon/2)
	c := 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
	return r * c
}

// Conversion factors between the wire (metric) and the samples store
// (imperial, inherited from the ElectraFi importer schema).
const (
	kmToMi  = 0.621371
	kphToMi = 0.621371
)

// Stale-session guards. A live session that's been "open" without a
// frame for longer than these gaps almost certainly straddles a real
// session boundary the recorder missed (Rivian's chargerState sticks
// at charging_ready/active for hours after unplug; WS drops; etc.),
// so the next incoming frame is treated as a NEW session instead of
// extending the old one. Same applies if SoC drops mid-charge — a
// real charge can't go backwards, so the user must have unplugged
// and driven between frames.
const (
	liveChargeMaxGap        = 30 * time.Minute
	liveChargeMaxSoCDropPct = 2.0
	liveDriveMaxGap         = 30 * time.Minute
	// driveResumeClockSkew is how far before the row's last write the new owner's first frame may be stamped (pod clocks differ by a few seconds).
	driveResumeClockSkew = 10 * time.Second

	// Drive-close debounce. vehicleState can emit a phantom P for a
	// frame or two mid-drive (observed 2026-07-14: P at 5 mph for 2-9s,
	// then D again) and closing on a single frame split real trips.
	// A P frame closes the drive immediately only when the stop is
	// corroborated (speed at/near zero, or Parallax gear agreeing on
	// P); otherwise P must persist for driveCloseDebounce — which also
	// covers the blackout case where the parking frame carries a stale
	// speed reading.
	driveCloseDebounce = 10 * time.Second
	driveCloseSpeedMph = 2.0

	// Merge-on-reopen. A drive that reopens within driveReopenWindow of
	// the previous close, with the odometer having barely moved, is the
	// same trip interrupted by a blip (or a parking-lot shuffle): resume
	// the previous accumulator/row instead of fragmenting into a stub.
	driveReopenWindow = 60 * time.Second
	driveReopenMaxMi  = 0.05

	// chargingPowerFloorKW is the minimum charger power that counts as
	// "actively charging" for the energy integral and meaningful-frame
	// tracking. Below this, Rivian is reporting parasitic / thermal /
	// cabin pre-cond draw while plugged in but idle, not real charging.
	chargingPowerFloorKW = 0.3

	// maxLivePowerKW is a hard physical ceiling on per-frame charger
	// power. Rivian packs accept ~220 kW on the highest-trim DCFC and
	// the largest CCS stations top out around 350 kW. Anything above
	// this is a corrupted Parallax frame (we've seen ~90 MW from a
	// single bad float) and must be dropped, not clamped — clamping
	// would silently ratchet the session peak to 400 kW. We discard
	// the frame instead so the running max is unaffected.
	maxLivePowerKW = 400.0

	// l2PowerThresholdKW separates AC home charging from DC fast
	// charging for the live power-integral fallback. J1772 / NACS AC
	// tops out at 19.2 kW; the lowest DCFC stations start around 25 kW.
	// Sessions whose peak stayed below this band are treated as L2 and
	// allowed to use the integrated energy when Parallax stays silent.
	l2PowerThresholdKW = 22.0

	// maxIntegrationGap caps the dt fed into the trapezoidal energy
	// integral. A WS dropout that goes silent for ten minutes shouldn't
	// inflate the integral by ten minutes × last-known power — frame
	// cadence is normally seconds, so a multi-minute gap is a signal
	// we don't know what happened in between. Cap dt so the integral
	// undercounts during silence rather than over.
	maxIntegrationGap = 2 * time.Minute
)

// Pack size for the SoC-delta energy fallback is looked up
// per-vehicle via StateMonitor.PackKWhFor; see vehicle_info.go for
// the model/trim → kWh table.

// liveSessions tracks in-flight drive and charge session accumulators
// for a single vehicle. Each transition from a "not driving" to a
// "driving" gear opens a liveDrive; transitioning back to P closes
// it and upserts into drives.Store. Same for chargerState → charging
// → disconnected/complete transitions.
type liveSessions struct {
	drive  *liveDrive
	charge *liveCharge

	// lastClosed retains the most recently debounce-closed drive so a
	// reopen within driveReopenWindow (with the odometer barely moved)
	// resumes it instead of fragmenting the trip. Deliberately NOT set
	// by applyMutualExclusion's charge-forced close — a drive ended by
	// plugging in must not be resumable. lastClosedAt is the frame time
	// of the close decision (endAt can be minutes earlier after a
	// telemetry blackout).
	lastClosed   *liveDrive
	lastClosedAt time.Time

	// Running counters used as samples.Sample.DriveNumber /
	// ChargeNumber. Incremented at each session open so dashboards can
	// group vehicle_state rows by counter without colliding with
	// electrafi-imported numbers (which are scoped per-export).
	driveCounter  int64
	chargeCounter int64

	// stuck is the charging state a charge with no plug indicator was
	// abandoned in by the stale guard, and the SoC since. The same state
	// with no SoC gain is the stuck state still, not a new charge (its
	// merged power sticks too, so it looks like one).
	stuck *stuckCharge

	// takeover tracks how this ownership's sessions came back after a takeover (rollout_obs.go); nil without a shared store, or once decided.
	takeover *takeoverTrack

	// Open-side readings for drives opened on motion (motion_drive.go): the last odometer reading and when it was seen, the last fix
	// with its own speed, and when the gear last turned P on a frame. Per frame; after a takeover they fill again from the next frames.
	motionOdoKm  float64
	motionOdoAt  time.Time
	motionParkAt time.Time
	motionFix    *motionFix
	// motionDriveEndAt is the end of the last drive this session closed, by any path (lastClosed is not set by every one).
	motionDriveEndAt time.Time
}

type stuckCharge struct {
	state string
	soc   float64
}

type liveDrive struct {
	// rejected is set when the database's live-session overlap guard
	// (migration 0041) refused this drive: another recorder already wrote
	// an overlapping drive for the vehicle. The drive keeps accumulating
	// and retries with a trimmed start (rejected_session.go); final marks
	// the close write, which always retries.
	rejected   bool
	rejectedAt time.Time
	final      bool
	// resumedFromDB: the drive was continued from its stored row at a takeover (resumeOpenDrive), not from the Redis snapshot.
	resumedFromDB bool
	// moved: some frame of the drive carried a speed above zero (maxSpeed misses the opening frame); ghostReason and ghostFlag: see ghost_drive.go.
	moved       bool
	ghostReason string
	ghostCount  bool
	ghostFlag   *atomic.Bool
	// touch throttles the periodic in-session re-upsert (touchLiveDrive).
	touch      touchGate
	trim       *sessionTrim
	id         string
	startedAt  time.Time
	number     int64
	startSoC   float64
	startOdoMi float64
	startLat   float64
	startLon   float64
	maxSpeed   float64 // mph
	sumSpeed   float64 // mph
	speedN     int
	// trailer integrates the trailer connector's state over the drive (trailer.go).
	trailer trailerAcc

	// locFixes counts the distinct location fixes the drive's driving frames carried (locKey is the last one's key: the GNSS fix
	// time when the frame has one, else the position). A truck that sends no live location repeats one stale fix, or none, however far
	// it goes. It is kept apart from path on purpose: path also takes route-fill points, and a counter that survives a handover
	// (snapshot) keeps a drive that moved with fixes from reading as "no location" on its last stretch.
	locFixes int
	locKey   string
	// locNoted: the closed drive was already logged and counted as "no location" (a drive that reopens and closes again is one drive).
	locNoted bool

	// Rolling "current end" so we can upsert as the drive grows. Each
	// state update refreshes these; the final values are what lands in
	// the drives table if the process dies mid-session.
	endAt    time.Time
	endSoC   float64
	endOdoMi float64
	endLat   float64
	endLon   float64

	// lastFixAt is the wall-clock time of the most recently appended
	// path point. Tracked separately from endAt because endAt updates
	// on every frame regardless of GPS validity; this only moves when
	// path actually grows. Used to detect lag windows long enough to
	// route-fill instead of leaving a straight-line shortcut.
	lastFixAt time.Time

	// lastFixTS is the GNSS timestamp (State.LocationFixAt) of the most
	// recently accepted path point. Parallax gnss is the GPS backbone
	// and vehicleState fills detail between its ticks — this enforces
	// fix-timestamp monotonicity so a stale vehicleState replay (the
	// gateway re-sends an old fix) can't drag the path backwards after
	// a newer Parallax fix has landed.
	lastFixTS time.Time

	// gearless: the drive's last driving frame was a motion view (motionView), not a reported driving gear, so a park reading does
	// not end it; power state leaving go, a fresh Parallax P or motionIdleClose without moving does. lastMovedAt is the last frame
	// that moved (speed over driveCloseSpeedMph or the odometer rising): a gearless drive ends there, not at the frame that closed it.
	gearless    bool
	lastMovedAt time.Time

	// pendingCloseAt is when the first uncorroborated P frame arrived.
	// Zero while driving; the close branch only commits once the stop
	// is corroborated or P has persisted past driveCloseDebounce.
	pendingCloseAt time.Time

	// path is the accumulated GPS trace for this drive, one [lat, lon]
	// pair per frame that carried a usable fix. Encoded with the
	// Google polyline algorithm and persisted on every upsert so a
	// crash mid-drive still leaves a real route on the row, not a
	// straight line. We deliberately do NOT thin / Douglas-Peucker the
	// path here -- the recorder's own frame cadence (∼one every few
	// seconds, throttled by Rivian's WS push frequency) already keeps
	// the trace short, and we'd rather store the raw points and
	// simplify in the renderer if it ever becomes a problem.
	path [][2]float64
}

type liveCharge struct {
	// rejected, rejectedAt, final, trim: see liveDrive.
	rejected   bool
	rejectedAt time.Time
	final      bool
	// touch throttles the periodic in-session re-upsert (touchLiveCharge).
	touch      touchGate
	trim       *sessionTrim
	id         string
	startedAt  time.Time
	number     int64
	startSoC   float64
	startOdoMi float64 // odometer when the charge opened; 0 if unknown
	lat        float64
	lon        float64
	maxPower   float64 // kW
	// limitPct is the last charge limit (1 to 100) the truck reported during the
	// session; 0 until one arrives. Persisted on the charge row.
	limitPct float64

	endAt      time.Time
	endSoC     float64
	finalState string
	// errSince is when an unbroken run of station-error frames began; zero outside one. lastState is the last raw frame state, which
	// finalState lags while a run is held. See noteState.
	errSince  time.Time
	lastState string

	// Running trapezoidal integral of ChargerPowerKW over wall-clock
	// time, in kWh. Used as the L2 energy fallback when Parallax never
	// emits a TotalChargedEnergyKWh — Rivian's vehicleState feed pushes
	// chargerPowerKW for L2 sessions even though Parallax stays silent.
	energyIntKWh float64
	lastPowerKW  float64
	lastPowerAt  time.Time

	// activeSeconds is the wall-clock time the session actually spent
	// charging (power >= chargingPowerFloorKW), accumulated alongside the
	// energy integral with the same idle-skip and gap-cap. Distinct from
	// endAt - startedAt, which spans the whole plugged-in period
	// including charging_ready / battery-conditioning idle. Persisted so
	// the UI can show real charging time instead of time-plugged-in.
	activeSeconds float64

	// net is the per-charge network pricing state (the cached station rate and the detection verdict), kept
	// between the builds of an open session; see NetworkMemo.
	net NetworkMemo

	// lastMeaningfulAt tracks the last frame where something real
	// happened: SoC moved up, charger power was above the idle floor,
	// or chargerState transitioned. The stale-session guard measures
	// its gap against this, not endAt, so a session can't be kept open
	// indefinitely by Rivian replaying sticky "charging_ready" frames.
	lastMeaningfulAt time.Time

	// lastProgressAt is the last frame where SoC rose or chargerState
	// changed, power aside. A vehicle with no plug indicator (an R2) can
	// keep reporting charging_active after the cable is pulled, and its
	// merged charger power sticks at the last value (zeros don't merge),
	// so power can't show the charge is over; the stale guard measures
	// such a charge against this instead.
	lastProgressAt time.Time
	// progressKWh and progressActiveSec are energyIntKWh and
	// activeSeconds as of lastProgressAt: the stale guard rolls a stuck
	// charge back to them, since the sticky power after the last
	// progress kept integrating (noteProgress).
	progressKWh       float64
	progressActiveSec float64

	// lastPowerSoC is the SoC at lastPowerAt, the start of a gap the next power frame may close.
	lastPowerSoC float64
	// gapKWh and gapSeconds are the energy and time credited for stretches with no power frames (a dropout over
	// maxIntegrationGap) from the SoC gained across them; gapKWh is part of energyIntKWh. clampedSeconds is every
	// second a gap was cut short of, credited or not; resumes counts the times this charge was picked up from its
	// stored row. All four ride on the floor's log line.
	gapKWh         float64
	gapSeconds     float64
	clampedSeconds float64
	resumes        int
	// baselineKWh and baselineAt are the stored row's energy and last write when this charge was resumed from it (0 and zero
	// otherwise). sessionBases remembers, per Rivian session (its start instant), the energy of earlier plug-ins that the
	// session's per-plug-in total does not carry (the last few sessions), and lastResumed the energy last returned: a session
	// seen for the first time decides its base from the energy held at that moment, one seen again reuses it (the feeds can
	// disagree about the current session during a lag), and the energy never goes down (see resumedEnergy).
	baselineKWh  float64
	baselineAt   time.Time
	sessionBases []sessionBaseEntry
	lastResumed  float64

	// floorNoted is set once the energy floor's counter and log have been written for this charge.
	floorNoted atomic.Bool
}

// stationErrorGrace is how long a run of station-error frames may last before it becomes the charge's final state. A home EVSE that
// flaps (error, connecting, active within seconds) is still charging; the open-charge predicates only know the active states, so
// letting each flap through made a session that was still adding energy read as finished.
const stationErrorGrace = 3 * time.Minute

// isStationError matches Rivian's "charging_station_error" (vehicleState and Parallax agree on it). The older "charging_station_err" is
// not held: isChargingCS treats it as terminal, so it closes the session before noteState sees it, and it has not been seen in the logs for 24 h.
func isStationError(state string) bool {
	return strings.EqualFold(strings.TrimSpace(state), "charging_station_error")
}

// noteState sets finalState from a frame's charger state, holding the previous state through a short run of station-error frames.
func (c *liveCharge) noteState(t time.Time, state string) {
	c.lastState = state
	if !isStationError(state) || c.finalState == "" || isStationError(c.finalState) {
		c.errSince = time.Time{}
		c.finalState = state
		return
	}
	if c.errSince.IsZero() {
		c.errSince = t
	}
	if t.Sub(c.errSince) >= stationErrorGrace {
		c.finalState = state
	}
}

// markMeaningful bumps lastMeaningfulAt if the incoming frame
// represents real activity: SoC ticked up, charger power was above
// the idle floor, or chargerState transitioned. Sticky-replay frames
// (same state, idle power, flat SoC) leave the timestamp alone so
// the stale-session guard can eventually trip.
func (c *liveCharge) markMeaningful(t time.Time, soc, kw float64, state string) {
	socUp := soc > c.endSoC
	active := kw >= chargingPowerFloorKW && kw <= maxLivePowerKW
	stateChanged := state != "" && state != c.lastState && !(c.lastState == "" && state == c.finalState)
	if socUp || active || stateChanged {
		c.lastMeaningfulAt = t
	}
	if socUp || stateChanged {
		c.lastProgressAt = t
	}
}

// noteLimit remembers the truck's charge limit if the frame carries a sane one; a
// frame without one (0, or out of range) leaves the last value alone.
func (c *liveCharge) noteLimit(pct float64) {
	if pct >= 1 && pct <= 100 {
		c.limitPct = pct
	}
}

// noteProgress records the energy integral and active time as of a
// progress frame (t is lastProgressAt). Call after accumulateEnergy.
func (c *liveCharge) noteProgress(t time.Time) {
	if c.lastProgressAt.Equal(t) {
		c.progressKWh, c.progressActiveSec = c.energyIntKWh, c.activeSeconds
	}
}

// accumulateEnergy advances c.energyIntKWh by the trapezoidal area
// between the previous power sample and (t, kw). Invalid frames (kw
// out of physical range) are skipped without resetting the anchor so
// the next valid frame still integrates against the last good one.
// dt is clamped at maxIntegrationGap so a WS dropout can't inflate
// the integral.
func accumulateEnergy(c *liveCharge, t time.Time, kw float64) {
	if kw < 0 || kw > maxLivePowerKW {
		return
	}
	// Idle plugged-in frames report sub-floor parasitic draw (sentry,
	// thermal, cabin pre-cond) that isn't real charging. Skip
	// integration entirely while idle, and drop the anchor on every
	// idle frame so a subsequent active frame can't integrate across
	// the idle gap (which would convert an hour of 0.2 kW + a 5 kW
	// wake-up frame into ~2.6 kWh of phantom energy).
	if kw < chargingPowerFloorKW {
		c.lastPowerAt = time.Time{}
		c.lastPowerKW = 0
		return
	}
	if !c.lastPowerAt.IsZero() {
		dt := t.Sub(c.lastPowerAt)
		if dt > 0 {
			if dt > maxIntegrationGap {
				dt = maxIntegrationGap
			}
			c.energyIntKWh += dt.Hours() * (c.lastPowerKW + kw) / 2
			// Same gated dt feeds the active-charging-time accumulator,
			// so idle plugged-in stretches don't count toward duration.
			c.activeSeconds += dt.Seconds()
		}
	}
	c.lastPowerAt = t
	c.lastPowerKW = kw
}

// accumulate is accumulateEnergy that also accounts for a gap. When the frame follows a dropout longer than
// maxIntegrationGap and the SoC rose across it, the energy the pack gained in the gap that the capped integral did
// not cover is credited, bounded by what the gap's own power could have delivered and by the SoC-implied pack
// energy times ChargeWallToPackFactor, and kept apart in gapKWh. Without a SoC rise or a pack size nothing is
// credited (the clamp stays), so a gap is never turned into energy by this alone.
func (c *liveCharge) accumulate(t time.Time, kw, soc, packKWh float64) {
	prevAt, prevKW, prevSoC, prevInt := c.lastPowerAt, c.lastPowerKW, c.lastPowerSoC, c.energyIntKWh
	accumulateEnergy(c, t, kw)
	if c.lastPowerAt.Equal(t) && !t.IsZero() {
		c.lastPowerSoC = soc
	} else {
		return
	}
	if prevAt.IsZero() || t.Sub(prevAt) <= maxIntegrationGap {
		return
	}
	cut := t.Sub(prevAt) - maxIntegrationGap
	c.clampedSeconds += cut.Seconds()
	if packKWh <= 0 || soc <= prevSoC {
		return
	}
	counted := c.energyIntKWh - prevInt
	byPower := t.Sub(prevAt).Hours()*(prevKW+kw)/2 - counted
	bySoC := (soc-prevSoC)/100*packKWh*ChargeWallToPackFactor - counted
	credit := math.Min(byPower, bySoC)
	if credit <= 0 {
		return
	}
	c.energyIntKWh += credit
	c.gapKWh += credit
	c.gapSeconds += cut.Seconds()
	c.activeSeconds += cut.Seconds()
}

// record is the central recorder entry point, called from every cache
// writer in monitor.go (REST seed, periodicRefresh, WS push, charging
// poller). It:
//
//  1. Writes a samples.Sample row with source="live" capturing the
//     merged State.
//  2. Detects drive-start (gear ∈ {R,N,D}) and charge-start
//     (chargerState → charging_*) transitions, opening a session
//     accumulator and upserting the opening stub.
//  3. On every update while a session is active, refreshes the stub's
//     end-state so a process crash still leaves a reasonable drive or
//     charge row in the table.
//  4. Detects drive-end (gear → P) and charge-end
//     (chargerState → charger_disconnected / charging_complete)
//     transitions, upserting the final row and clearing the
//     accumulator.
//
// All store writes are best-effort: errors are logged and swallowed
// so recording failures never break the live-state HTTP path.
func (m *StateMonitor) record(ctx context.Context, vehicleID string, prev, curr *State) {
	m.noteScheduleNudge(vehicleID, prev, curr)
	m.recordFrame(ctx, vehicleID, prev, curr, true /* lifecycle */)
}

// recordSampleOnly writes the sample row and updates the live-cache
// counters but does NOT run drive/charge lifecycle handlers. Used by
// the REST periodic refresh path: a stale REST snapshot can carry an
// outdated gear/chargerState (the gateway replays its last cached
// frame for cars in cellular dead-zones), and lifecycle decisions
// driven from there fragment a single real drive into many 2-3 min
// stub drives. Lifecycle should only be driven by the WS push and the
// initial REST seed; subsequent REST is pure cache fill.
func (m *StateMonitor) recordSampleOnly(ctx context.Context, vehicleID string, prev, curr *State) {
	m.recordFrame(ctx, vehicleID, prev, curr, false /* lifecycle */)
}

// minSampleSpacing is the floor between two persisted vehicle_state
// rows for one vehicle. Chosen to match the lower bound
// internal/recap/power.go applies when deriving power, so the writer
// never produces an interval the analysis has to discard.
//
// Well below the recorder's real cadence (1–5 s driving, ~30 s
// parked), so no genuine sample is lost — it only collapses the
// near-simultaneous writes that several feeds make of the same state.
const minSampleSpacing = 500 * time.Millisecond

// claimSampleSlot reports whether a sample stamped at is far enough
// from the last persisted one to be written, and records it if so.
// First sample for a vehicle always wins.
//
// Out-of-order frames (at before the last write) are also rejected:
// the samples table is read as a time series and a backwards row
// would produce a negative interval downstream.
func (m *StateMonitor) claimSampleSlot(vehicleID string, at time.Time) bool {
	m.sampleMu.Lock()
	defer m.sampleMu.Unlock()
	if m.lastSampleAt == nil {
		m.lastSampleAt = make(map[string]time.Time)
	}
	last, ok := m.lastSampleAt[vehicleID]
	if ok && at.Sub(last) < minSampleSpacing {
		return false
	}
	m.lastSampleAt[vehicleID] = at
	return true
}

// forgetSampleSlot drops a vehicle's spacing cursor. Called on
// Unsubscribe so a re-subscribe isn't gated by a stale timestamp.
func (m *StateMonitor) forgetSampleSlot(vehicleID string) {
	m.sampleMu.Lock()
	defer m.sampleMu.Unlock()
	delete(m.lastSampleAt, vehicleID)
	m.parked.forget(vehicleID)
}

func (m *StateMonitor) recordFrame(ctx context.Context, vehicleID string, prev, curr *State, lifecycle bool) {
	if curr == nil {
		return
	}
	// Accounts that share this vehicle record the same frame on their own monitors (shared_feed.go).
	m.publishFrame(vehicleID, curr, lifecycle)

	// The vehicle reports its own usable pack capacity on every
	// vehicleState push (batteryCapacity field). Fold that into the
	// in-memory vehicleInfo cache so PackKWhFor prefers it over the
	// static InferPackKWh lookup table — the vehicle's self-report
	// is authoritative (and tracks the real pack, not a model-year
	// nameplate).
	if curr.BatteryCapacityKWh > 0 {
		m.observeBatteryCapacity(vehicleID, curr.BatteryCapacityKWh)
	}

	// Use a detached context with a generous timeout so recorder
	// writes can't block cache updates on a slow disk. context.Background
	// because the caller's ctx may be about to be cancelled (e.g. on
	// subscription shutdown) and we still want the last sample to land.
	//
	// 10s is well over what an idle Postgres needs (sub-millisecond)
	// but covers (a) Synology HDD-backed volumes during a checkpoint,
	// (b) the period right after migration 0007 when the new
	// vehicle_state partition indexes are warming, and (c) any
	// transient lock wait. Anything still slower than this points to
	// a real DB problem worth surfacing.
	wctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = ctx // reserved for future backpressure signals

	m.sessMu.Lock()
	sess := m.sessions[vehicleID]
	if sess == nil {
		// First contact for this vehicle in this process. If a
		// LiveStateStore is wired and this is the first attempt for
		// this vehicle (post-boot or post-Unsubscribe), try to
		// rehydrate the in-flight accumulator from Redis so a pod
		// restart or lease handoff mid-drive doesn't fragment the
		// session into a new drive row. The recorder's own
		// stale-session guards (liveDriveMaxGap / liveChargeMaxGap)
		// still run on the next lifecycle pass and will drop
		// rehydrated state that's clearly out of date.
		sess = m.maybeRehydrate(vehicleID, curr)
		m.beginTakeover(vehicleID, sess)
		m.sessions[vehicleID] = sess
	}

	var driveNum, chargeNum int64
	var snap LiveStateSnapshot
	saveSnapshot := false
	if lifecycle {
		// Physical-invariant guard: a car can't be driving and
		// charging at the same time. If the current frame says it's
		// doing one, any open accumulator for the OTHER must be
		// stale (Rivian's charger fields stick across unplug + drive
		// cycles, and the WS occasionally drops mid-session).
		// Force-close it BEFORE the lifecycle handlers so the new
		// gear/charge state opens a clean session instead of
		// extending the wrong one.
		//
		// The lifecycle sees lifecycleView(curr): a frame that says
		// both driving and charging is resolved by motion to one of
		// them, so a stale gear or stuck charger fields can't close and
		// reopen both sessions on every frame. The sample row keeps the
		// raw frame.
		lc := sess.lifecycleView(sess.motionView(curr, prev, m), m)
		openBefore := sess.drive
		sess.applyMutualExclusion(lc, m, wctx)
		driveBefore, chargeBefore := sess.drive, sess.charge

		// Handle session lifecycle so the sample row carries the
		// right drive_number / charge_number for this frame.
		driveNum = sess.handleDriveLifecycle(lc, prev, m, wctx)
		chargeNum = sess.handleChargeLifecycle(lc, prev, m, wctx)
		if openBefore != nil && sess.drive != openBefore {
			// Every close path (park, charging, leaving go, idle, stale gap): motion from before this end opens nothing.
			sess.motionDriveEndAt = openBefore.endAt
		}
		m.noteTakeover(vehicleID, sess, curr, driveBefore, chargeBefore)

		// Snapshot the post-lifecycle accumulator while we still
		// hold sessMu; the actual Redis write happens after unlock
		// so a slow round-trip doesn't serialise other vehicles'
		// frames behind it.
		if m.liveStateStore != nil {
			snap = sess.snapshot()
			saveSnapshot = true
		}
	} else {
		// Sample-only path: don't open or close any session, but DO
		// stamp the sample with whatever drive/charge is currently
		// open so the row stitches into the right session in the UI.
		if sess.drive != nil {
			driveNum = sess.drive.number
		}
		if sess.charge != nil {
			chargeNum = sess.charge.number
		}
	}
	m.sessMu.Unlock()

	if saveSnapshot {
		if m.deferringWrites() {
			m.catchup.setSnapshot(vehicleID, snap)
		} else {
			m.persistLiveState(vehicleID, snap)
		}
	}

	// Sample insert: one row per cache update, floored at
	// minSampleSpacing.
	//
	// "Naturally throttled" was the old assumption here, and it was
	// wrong. record() is reached from five independent writers — the
	// REST seed, the vehicleState WS push, the Parallax GNSS and
	// drive-dynamics subscribers, and the live-session applier — plus
	// recordSampleOnly from periodicRefresh. Each stamps its own At
	// (driveDynamicsSubscriber literally sets At = time.Now()), so
	// two feeds observing the SAME vehicle state milliseconds apart
	// produce two rows whose timestamps differ. The store's
	// ON CONFLICT (vehicle_id, at) key is exact, so it never fires
	// and both rows persist.
	//
	// Measured: 35,393 sub-0.5 s pairs in 30 days, 18,171 of them
	// carrying identical speed AND battery level. It began the week
	// of 2026-07-13, when the Parallax subscription was widened to
	// more topics, and lands mostly while the car is stationary —
	// parked frames (closures, locks, 12 V) change nothing the sample
	// records, but still trigger a write.
	//
	// Downstream this is not cosmetic: internal/recap/power.go models
	// power from dv/dt, and two rows 1 ms apart with different speeds
	// yield ~24,600 m/s^2. Flooring the writer at the same 0.5 s the
	// model floors its reader means the recorder now guarantees what
	// the analysis assumes.
	//
	// Dropping the loser of a 500 ms race is safe because every
	// caller passes the MERGED cache, not its own bare frame: each
	// writer copies m.cache[vehicleID], folds in its own fields,
	// stores it back, and hands that to record(). So a dropped
	// frame's data is already in the cache and lands in the next
	// accepted sample — the floor delays persistence by at most
	// 500 ms, it does not discard readings.
	//
	// The floor guards only the sample write. Lifecycle handling ran
	// above and must still see every frame — a gear or charger-state
	// transition arriving 100 ms after the previous sample is real
	// and must not be dropped. (dynamics.vehicle.gear is authoritative
	// for drive-open.)
	//
	// This is a rate limiter, not the end state: row count still
	// scales with topic count, and the Parallax migration keeps
	// adding topics. See docs/ROADMAP.md, "Decouple sample
	// persistence from frame arrival", for the sampler design that
	// replaces it.
	if (m.samplesStore != nil || m.deferringWrites()) && m.claimSampleSlot(vehicleID, curr.At) {
		s := samples.Sample{
			VehicleID:       vehicleID,
			At:              curr.At,
			BatteryLevelPct: curr.BatteryLevelPct,
			RangeMi:         curr.DistanceToEmpty * kmToMi,
			OdometerMi:      curr.OdometerKm * kmToMi,
			Lat:             curr.Latitude,
			Lon:             curr.Longitude,
			SpeedMph:        curr.SpeedKph * kphToMi,
			ShiftState:      curr.Gear,
			DriveMode:       curr.DriveMode,
			ChargingState:   curr.ChargerState,
			ChargerStatus:   curr.ChargerStatus,
			PowerState:      curr.PowerState,
			ChargerPowerKW:  curr.ChargerPowerKW,
			ChargeLimitPct:  curr.ChargeTargetPct,
			InsideTempC:     curr.CabinTempC,
			OutsideTempC:    curr.OutsideTempC,
			DriveNumber:     driveNum,
			ChargeNumber:    chargeNum,
			Source:          "live",
		}
		// Only attach a fix timestamp when the gateway actually
		// reported one. The Rivian client zeros LocationFixAt
		// when the GNSS @defer slice is missing from the WS
		// frame; persisting that zero would later read back as
		// an epoch fix and the UI would render an ~17M-hour
		// "stale fix" badge.
		if !curr.LocationFixAt.IsZero() {
			fix := curr.LocationFixAt
			s.LocationFixAt = &fix
		}
		// Elevation lookup is best-effort: cache hits return in
		// microseconds, misses kick off an async tile fetch and
		// return ok=false so the column lands NULL. The next sample
		// on the now-warm tile gets a real altitude. We never block
		// the WS hot path on a network round trip.
		if m.elevation != nil && (curr.Latitude != 0 || curr.Longitude != 0) {
			if alt, ok := m.elevation.Lookup(curr.Latitude, curr.Longitude); ok {
				s.AltitudeM = &alt
			}
		}
		// Tire pressure: persist the minimum of the four corners
		// (in bar). Drop zeros — the gateway emits 0 when the
		// TPMS sensor hasn't been polled recently or after a
		// long park. Need at least one non-zero corner to record
		// anything; otherwise leave NULL.
		if minBar := minNonZero4(curr.TirePressureFLBar, curr.TirePressureFRBar, curr.TirePressureRLBar, curr.TirePressureRRBar); minBar > 0 {
			b := minBar
			s.TirePressureMinBar = &b
		}
		// Pack cell temperatures (from the Parallax battery_state topic,
		// carried across frames by mergeState). Record when we have a
		// reading; the avg gates all three since Rivian sends them
		// together — a zero avg means no frame yet, leave NULL.
		if curr.PackTempAvgC != 0 {
			avg, mx, mn := curr.PackTempAvgC, curr.PackTempMaxC, curr.PackTempMinC
			s.PackTempAvgC, s.PackTempMaxC, s.PackTempMinC = &avg, &mx, &mn
		}
		if m.deferringWrites() {
			// Replay catch-up: batched, see replay_catchup.go. Not thinned: the
			// replayed history stands in for a truck's whole record.
			m.catchup.addSample(vehicleID, s)
		} else if m.parkedDedupe && !m.parked.shouldWrite(s) {
			// Parked and unchanged since the last written row: the next change or
			// the heartbeat carries it (parked_dedupe.go).
		} else if sctx, ok := m.fenceCtx(wctx, vehicleID, "samples"); !ok {
			// Not ours to write (group lost, or in the post-steal warm-up): skip the sample INSERT only.
			// The frame has already gone through the accumulators above (drive and charge totals, live
			// state), so a steal costs a charge no energy; only the raw vehicle_state row is not written.
		} else if err := m.samplesStore.InsertBatch(sctx, []samples.Sample{s}); errors.Is(err, fence.ErrFenced) {
			m.refuse(vehicleID, "samples")
		} else if err != nil {
			// Warn (not Debug) — this is the only place a silent
			// vehicle_state write failure shows up, and a quiet
			// failure is exactly what produces "the drive list has
			// the drive but the map is empty". Anything that wants
			// to silence it can lift the level back via slog.
			m.logger.Warn("live sample insert failed", "vehicle", vehicleID, "err", err.Error())
		}
	}
}

// applyMutualExclusion enforces the physical invariant that a car
// can't be driving and charging simultaneously. Closes whichever
// accumulator contradicts the current frame. Must be called with
// m.sessMu held.
func (s *liveSessions) applyMutualExclusion(curr *State, m *StateMonitor, ctx context.Context) {
	driving := isDrivingGear(curr.Gear)
	chargingNow := isChargingCS(curr.ChargerState) && s.plugged(curr)
	// These closes finish a session like the normal close paths do: a
	// last upsert that retries a rejected row once, then the close hook
	// (charge notifications, drive weather) unless the row is a phantom
	// or another recorder's. They used to upsert and drop the session
	// without the hook.
	if driving && s.charge != nil {
		m.logger.Info("closing live charge: gear is driving",
			"vehicle", curr.VehicleID, "id", s.charge.id, "gear", curr.Gear)
		s.charge.finalState = "abandoned"
		s.charge.final = true
		m.upsertLiveCharge(ctx, curr.VehicleID, s.charge)
		closedRow := m.liveChargeRow(curr.VehicleID, s.charge)
		phantom := s.charge.blip()
		rejected := s.charge.rejected
		s.charge = nil
		m.mu.Lock()
		delete(m.lastSession, curr.VehicleID)
		delete(m.chargeBond, curr.VehicleID)
		delete(m.lastSessionFor, curr.VehicleID)
		m.mu.Unlock()
		// A charge abandoned with next to nothing in it isn't worth a
		// "charge finished" notification.
		if !phantom && !rejected && closedRow.EnergyAddedKWh >= mutexChargeHookMinKWh {
			m.fireChargeCloseHook(closedRow)
		}
	}
	if chargingNow && s.drive != nil {
		m.logger.Info("closing live drive: car is charging",
			"vehicle", curr.VehicleID, "id", s.drive.id, "charger_state", curr.ChargerState)
		s.drive.final = true
		s.drive.trimIdleTail()
		m.upsertLiveDrive(ctx, curr.VehicleID, s.drive)
		closedRow := m.liveDriveRow(curr.VehicleID, s.drive)
		m.noteLocationUnavailable(curr.VehicleID, s.drive)
		phantom := s.drive.phantom()
		rejected := s.drive.rejected
		s.drive = nil
		// A drive that ran straight into charging only gets the hook
		// (weather) if it was a real drive.
		if !phantom && !rejected && (closedRow.EndedAt.Sub(closedRow.StartedAt) >= mutexDriveHookMinDur ||
			closedRow.DistanceMi >= mutexDriveHookMinMi) {
			m.fireDriveCloseHook(closedRow)
		}
	}
}

// chargeHookMinKWh is the energy below which a closed charge fires no close
// hook (push, receipts sync): the ledger's crumb threshold (ledger.CrumbKWh).
const chargeHookMinKWh = 0.05

// Thresholds for the close hooks of sessions closed by
// applyMutualExclusion: a forced close is often a fragment (a stale
// gear, stuck charger fields), and its hooks notify the user or fetch
// weather.
const (
	mutexChargeHookMinKWh = 1.0
	mutexDriveHookMinDur  = 60 * time.Second
	mutexDriveHookMinMi   = 0.1
)

// hookOnceMax bounds the fired-hook set; past it, entries older than
// hookOnceTTL are dropped (a session closes once, and a duplicate close
// comes seconds or minutes later, not a day).
const (
	hookOnceMax = 1024
	hookOnceTTL = 24 * time.Hour
)

// hookOnce reports whether the close hook for session id (kind "d" or
// "c") may fire, recording it: every close path fires a session's hook
// at most once, however many times it's closed (a flap closed the same
// charge id hundreds of times).
func (m *StateMonitor) hookOnce(kind, id string) bool {
	now := m.clock()
	key := kind + "|" + id
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hooksFired == nil {
		m.hooksFired = map[string]time.Time{}
	}
	if _, done := m.hooksFired[key]; done {
		return false
	}
	if len(m.hooksFired) >= hookOnceMax {
		for k, at := range m.hooksFired {
			if now.Sub(at) > hookOnceTTL {
				delete(m.hooksFired, k)
			}
		}
		if len(m.hooksFired) >= hookOnceMax {
			m.hooksFired = map[string]time.Time{}
		}
	}
	m.hooksFired[key] = now
	return true
}

var hookFiredObserver atomic.Pointer[func(typ string)]

// SetCloseHookObserver tells f each close hook that fires ("drive" or "charge"), after the once-per-session and replay gates. Set once at boot.
func SetCloseHookObserver(f func(typ string)) { hookFiredObserver.Store(&f) }

func noteHookFired(typ string) {
	if f := hookFiredObserver.Load(); f != nil {
		(*f)(typ)
	}
}

// fireChargeCloseHook runs the charge close hook for row, once per
// session, unless hooks are off (none set, or replay catch-up).
func (m *StateMonitor) fireChargeCloseHook(row charges.Charge) {
	if m.chargeCloseHook == nil || m.quietHooks.Load() || !m.hookOnce("c", row.ID) {
		return
	}
	noteHookFired("charge")
	bg.Go(func() { m.runChargeCloseHook(row) })
}

// fireDriveCloseHook is fireChargeCloseHook for drives.
func (m *StateMonitor) fireDriveCloseHook(row drives.Drive) {
	m.nav.clear(row.VehicleID, NavClearDrive)
	if m.driveCloseHook == nil || m.quietHooks.Load() || !m.hookOnce("d", row.ID) {
		return
	}
	noteHookFired("drive")
	bg.Go(func() { m.runDriveCloseHook(row) })
}

// switchMovedMi: the odometer moving this far since the open charge
// began means the car is driving, whatever the charger fields say.
const switchMovedMi = 0.05

// lifecycleView is the frame the session lifecycle acts on. A frame that
// says both driving (gear D/R/N) and charging (plugged, charging_active)
// is a contradiction: Rivian's charger fields stick after an unplug, and
// a replayed gear can read D while the car charges (the 2026-10-10 flap,
// where the recorder then closed and reopened both sessions on every
// frame). Motion settles it: speed over driveCloseSpeedMph, the odometer
// moving switchMovedMi since the open charge began, or a fresh Parallax
// driving gear mean driving, and the lifecycle sees the charger fields
// as unknown; otherwise the car is charging and it sees gear P. Frames
// that don't contradict themselves pass through unchanged (an unplug
// followed by D still closes the charge and opens the drive at once).
//
// Must be called with m.sessMu held.
func (s *liveSessions) lifecycleView(curr *State, m *StateMonitor) *State {
	if !isDrivingGear(curr.Gear) || !(isChargingCS(curr.ChargerState) && s.plugged(curr)) {
		return curr
	}
	moving := curr.SpeedKph*kphToMi > driveCloseSpeedMph
	if c := s.charge; c != nil && c.startOdoMi > 0 && curr.OdometerKm > 0 &&
		curr.OdometerKm*kmToMi-c.startOdoMi >= switchMovedMi {
		moving = true
	}
	if g, at := m.lastParallaxGear(curr.VehicleID); isDrivingGear(g) && !at.IsZero() && m.since(at) < 30*time.Second {
		moving = true
	}
	view := *curr
	if moving {
		view.ChargerState, view.ChargerStatus, view.ChargerPowerKW = "", "", 0
	} else {
		view.Gear = "P"
	}
	return &view
}

// handleDriveLifecycle manages the drive accumulator across a single
// state transition. Returns the drive_number to stamp on this frame's
// sample row (0 if not currently driving).
//
// Must be called with m.sessMu held.
func (s *liveSessions) handleDriveLifecycle(curr, prev *State, m *StateMonitor, ctx context.Context) int64 {
	driving := isDrivingGear(curr.Gear)

	// Stale-session guard (drive). If the accumulator hasn't seen a
	// frame in a long time, the WS likely dropped and reconnected on
	// a fresh drive — close the old in-memory session so we don't
	// straddle two real drives.
	//
	// Gate on a strictly-forward clock delta. State.At is now
	// wall-clock so this should always be ≥0, but a defensive
	// gap > 0 guard keeps us safe against future regressions
	// (a regressed clock used to fragment trips into 3-min
	// stubs whenever a frame carried a stale GNSS timestamp)
	// and any out-of-order frame ordering bugs.
	if driving && s.drive != nil {
		gap := curr.At.Sub(s.drive.endAt)
		if gap > liveDriveMaxGap {
			m.logger.Info("closing stale live drive",
				"vehicle", curr.VehicleID,
				"id", s.drive.id,
				"gap", gap.Round(time.Second))
			s.drive.final = true // closed for good: no longer an open drive anyone may resume
			s.drive.trimIdleTail()
			m.upsertLiveDrive(ctx, curr.VehicleID, s.drive)
			m.noteLocationUnavailable(curr.VehicleID, s.drive)
			s.drive = nil
		}
	}

	// Open new drive on transition P/"" → D/R/N — unless this is a
	// reopen right after a debounced close, in which case resume the
	// previous accumulator: same row id, stats and path continue. This
	// heals any blip that slips past the close debounce and folds
	// parking-lot D-P-D shuffles into one drive instead of stub rows.
	if driving && s.drive == nil {
		if lc := s.lastClosed; lc != nil {
			since := curr.At.Sub(s.lastClosedAt)
			odoNow := curr.OdometerKm * kmToMi
			if since >= 0 && since <= driveReopenWindow &&
				(odoNow <= 0 || odoNow-lc.endOdoMi <= driveReopenMaxMi) {
				m.logger.Info("resuming just-closed live drive",
					"vehicle", curr.VehicleID, "id", lc.id,
					"gap", since.Round(time.Second).String())
				lc.pendingCloseAt = time.Time{}
				s.drive = lc
				s.lastClosed = nil
				// Fall through to the ongoing-drive block below, which
				// folds this frame into the resumed accumulator and
				// re-upserts the row.
			}
		}
	}
	// A takeover without the Redis snapshot (evicted, Redis restarted, older than the stale gap) finds the drive in the database instead of
	// opening a second row for the same trip (zero-impact deploys, G2a). Charges have always done this (resumeOpenCharge).
	if driving && s.drive == nil && m.driveDBResume {
		if resumed := m.resumeOpenDrive(ctx, curr); resumed != nil {
			s.driveCounter++
			resumed.number = s.driveCounter
			s.drive = resumed
		}
	}
	// A takeover whose only sign of driving is the gear the REST seed carried (the cloud's last known value, which can lag a stop by seconds)
	// opens nothing: a live Parallax gear frame, motion or real speed must say so. Else the new pod opens a 0 mi ghost drive beside the
	// trip the old pod just closed.
	if driving && s.drive == nil && m.seedGearOnly(curr, s) {
		return 0
	}
	if driving && s.drive == nil {
		s.driveCounter++
		odoMi := curr.OdometerKm * kmToMi
		s.drive = &liveDrive{
			id:         liveSessionID(curr.VehicleID, "d", curr.At),
			startedAt:  curr.At,
			number:     s.driveCounter,
			startSoC:   curr.BatteryLevelPct,
			startOdoMi: odoMi,
			startLat:   curr.Latitude,
			startLon:   curr.Longitude,
			endAt:      curr.At,
			endSoC:     curr.BatteryLevelPct,
			endOdoMi:   odoMi,
			endLat:     curr.Latitude,
			endLon:     curr.Longitude,
			moved:      curr.SpeedKph > 0,
			ghostFlag:  new(atomic.Bool),
		}
		s.drive.ghostReason = m.ghostReasonAtOpen(s, curr, prev)
		if curr.motion && curr.motionStartOdoKm > 0 {
			// Opened on motion: the truck was already moving, so it started where the frame before stood.
			s.drive.startOdoMi = curr.motionStartOdoKm * kmToMi
		}
		s.drive.noteMotion(curr)
		if curr.motion {
			m.logger.Info("drive opened on motion with no driving gear",
				"vehicle", shortVehicle(curr.VehicleID), "id", s.drive.id, "gear", curr.Gear, "speed_mph", math.Round(curr.SpeedKph*kphToMi))
		}
		s.drive.trailer.observe(curr.At, curr.TrailerState)
		s.drive.observeFix(curr)
		if curr.Latitude != 0 || curr.Longitude != 0 {
			if validCoord(curr.Latitude, curr.Longitude) {
				s.drive.path = append(s.drive.path, [2]float64{curr.Latitude, curr.Longitude})
				s.drive.lastFixAt = curr.At
			} else {
				noteRoutePointRefused("fix_offglobe", s.drive.id)
			}
		}
		m.upsertLiveDrive(ctx, curr.VehicleID, s.drive)
		return s.drive.number
	}

	// Drive ongoing: update running end state and speed aggregates.
	if driving && s.drive != nil {
		mph := curr.SpeedKph * kphToMi
		if mph > s.drive.maxSpeed {
			s.drive.maxSpeed = mph
		}
		if mph > 0 {
			s.drive.moved = true
			s.drive.sumSpeed += mph
			s.drive.speedN++
		}
		// endAt is monotonic-forward only. A regressed clock from
		// any source must not pull the row's "ended_at" backwards
		// — that path produced negative-duration rows in the past.
		if curr.At.After(s.drive.endAt) {
			s.drive.endAt = curr.At
		}
		s.drive.endSoC = curr.BatteryLevelPct
		s.drive.trailer.observe(curr.At, curr.TrailerState)
		if odoMi := curr.OdometerKm * kmToMi; odoMi > 0 {
			// The opening frame can lack an odometer (a failed REST seed after a
			// restart); the first frame that has one is then the start, or the
			// drive would measure the truck's whole odometer.
			if s.drive.startOdoMi <= 0 {
				s.drive.startOdoMi = odoMi
			}
			s.drive.endOdoMi = odoMi
		}
		s.drive.noteMotion(curr)
		// A driving frame cancels any pending (uncorroborated) close —
		// the P that started it was a phantom blip.
		s.drive.pendingCloseAt = time.Time{}
		s.drive.observeFix(curr)
		if curr.Latitude != 0 || curr.Longitude != 0 {
			// Fix-timestamp monotonicity: Parallax gnss is the GPS
			// backbone and vehicleState fills detail between its ticks —
			// but a stale vehicleState replay (the gateway re-sends an
			// old fix) must not drag the path/end position backwards
			// after a newer Parallax fix has landed.
			fresh := curr.LocationFixAt.IsZero() || s.drive.lastFixTS.IsZero() ||
				curr.LocationFixAt.After(s.drive.lastFixTS)
			if fresh {
				s.drive.endLat = curr.Latitude
				s.drive.endLon = curr.Longitude
				m.appendDrivePath(ctx, curr.VehicleID, s.drive, curr.Latitude, curr.Longitude, curr.At)
				if !curr.LocationFixAt.IsZero() {
					s.drive.lastFixTS = curr.LocationFixAt
				}
			}
		}
		// Periodically re-upsert so a crash preserves the latest
		// state. Cheap: single-row upsert against a sub-1k-row table.
		// (Batched during replay catch-up, see replay_catchup.go.)
		m.touchLiveDrive(ctx, curr.VehicleID, s.drive)
		return s.drive.number
	}

	// Close drive on transition D/R/N → P — debounced. vehicleState
	// emits phantom P blips mid-drive (observed: P at 5 mph for 2-9s,
	// then D again) and closing on a single frame split real trips.
	// Commit the close only when the stop is corroborated: speed
	// at/near zero, a fresh Parallax gear frame agreeing on P, or P
	// persisting past driveCloseDebounce (covers the blackout case
	// where the parking frame carries a stale speed). A fresh Parallax
	// frame still saying R/N/D vetoes the fast paths — the veto decays
	// with frame freshness, so it can't hold the drive open forever.
	if !driving && s.drive != nil {
		if s.drive.pendingCloseAt.IsZero() {
			s.drive.pendingCloseAt = curr.At
		}
		mph := curr.SpeedKph * kphToMi
		pxGear, pxAt := m.lastParallaxGear(curr.VehicleID)
		pxFresh := !pxAt.IsZero() && m.since(pxAt) < 30*time.Second
		pxParked := pxFresh && pxGear == "P"
		pxDriving := pxFresh && isDrivingGear(pxGear)
		// A gearless drive reaches here only when motionView found it over (left go, a fresh P, idle): nothing to debounce.
		confirmed := s.drive.gearless || pxParked ||
			(!pxDriving && (mph <= driveCloseSpeedMph ||
				curr.At.Sub(s.drive.pendingCloseAt) >= driveCloseDebounce))
		if !confirmed {
			// Not corroborated yet: keep the drive open and stamp this
			// sample with the still-open drive number. Either a driving
			// frame arrives (blip → pendingCloseAt clears above) or the
			// debounce expires on a later P frame.
			return s.drive.number
		}
		// A gearless drive ends at its last moving frame (motion_drive.go).
		s.drive.trimIdleTail()
		// The parking frame carries the drive's true final odometer.
		// The ongoing-drive block above only advances end state while
		// the gear reads driving, so if a telemetry gap swallowed the
		// last stretch before the car stopped (Rivian's stream can go
		// quiet for minutes, then resume already in P), the last
		// *driving* frame we saw undercounts distance and ends the trip
		// early. Fold the parking frame's odometer in here. Advance
		// ended_at / end position only when the odometer actually grew
		// across the gap — that's the signal the car was driving, not
		// idling; without it, post-park idle before the first P frame
		// would be miscounted as drive time.
		if odoMi := curr.OdometerKm * kmToMi; odoMi > s.drive.endOdoMi {
			s.drive.endOdoMi = odoMi
			s.drive.endSoC = curr.BatteryLevelPct
			if end := foldedDriveEnd(s.drive, curr); end.After(s.drive.endAt) {
				s.drive.endAt = end
			}
			if curr.Latitude != 0 || curr.Longitude != 0 {
				s.drive.endLat = curr.Latitude
				s.drive.endLon = curr.Longitude
			}
		}
		// Map endpoint splice: extend the polyline to the parking spot.
		// After a telemetry blackout the odometer fold above fixes the
		// numbers but the path still ended at the last live fix — this
		// route-fills from there to the parking frame's location so the
		// rendered route reaches the true endpoint.
		m.appendDrivePath(ctx, curr.VehicleID, s.drive, curr.Latitude, curr.Longitude, curr.At)
		s.drive.final = true // a rejected drive retries once more at close
		m.upsertLiveDrive(ctx, curr.VehicleID, s.drive)
		// Snapshot the row before the close hook fires so any async
		// hook sees the persisted shape, not a half-mutated
		// accumulator. Hooks run with their own ctx so a slow
		// network call (weather fetch) can't block the recorder.
		closedRow := m.liveDriveRow(curr.VehicleID, s.drive)
		m.noteLocationUnavailable(curr.VehicleID, s.drive)
		// Phantom drives (zero duration + zero deltas) were skipped by
		// upsertLiveDrive and never reached the store — don't run the
		// post-close hook for them either.
		phantom := s.drive.phantom()
		// Still rejected after the close retry: another recorder owns
		// this drive, so its hooks are that recorder's to fire.
		rejected := s.drive.rejected
		n := s.drive.number
		// Retain for merge-on-reopen: a driving frame arriving within
		// driveReopenWindow (odometer barely moved) resumes this row.
		s.lastClosed = s.drive
		s.lastClosedAt = curr.At
		s.drive = nil
		// Not for drives replayed during catch-up: a first connect
		// backfills weeks of them, each fetching weather.
		if !phantom && !rejected {
			m.fireDriveCloseHook(closedRow)
		}
		return n
	}
	return 0
}

// foldedDriveEnd is the ended_at for a drive closed by a parking frame that
// arrived after a telemetry gap. curr.At is wall-clock arrival, so after a
// blackout (the car parks and sleeps for hours before the socket is back) it is
// when we noticed, not when the drive ended. Prefer the parking frame's own GPS
// fix time when it falls inside the gap, and never run past the stale-session
// bound (liveDriveMaxGap) beyond the last frame that saw the drive moving.
func foldedDriveEnd(d *liveDrive, curr *State) time.Time {
	end := curr.At
	if fix := curr.LocationFixAt; !fix.IsZero() && fix.After(d.endAt) && !fix.After(curr.At) {
		end = fix
	}
	if limit := d.endAt.Add(liveDriveMaxGap); end.After(limit) {
		end = limit
	}
	return end
}

// driveDistanceMi is the distance driven, 0 while the start odometer is still
// unknown (never the whole odometer reading) or the end is behind the start.
func driveDistanceMi(d *liveDrive) float64 {
	if d.startOdoMi <= 0 || d.endOdoMi < d.startOdoMi {
		return 0
	}
	return d.endOdoMi - d.startOdoMi
}

// runChargeCloseHook invokes the configured ChargeCloseHook with a
// detached context bounded by hookTimeout. Best-effort: panics and
// errors are caught/logged so a buggy hook can't crash the recorder.
// appendDrivePath appends a GPS fix to the drive's path, deduping
// consecutive identical points (Rivian replays the last cached fix for
// several frames around park events) and route-filling across long gaps:
// if the last appended fix is far enough behind in time AND the straight-
// line jump is long enough to look wrong on a map, ask the routing engine
// for a road-snapped shape and splice it in. Shared by the ongoing-drive
// frame path and the close-time endpoint splice. Must be called with
// m.sessMu held (it mutates the accumulator).
func (m *StateMonitor) appendDrivePath(ctx context.Context, vehicleID string, d *liveDrive, lat, lon float64, at time.Time) {
	if lat == 0 && lon == 0 {
		return
	}
	if !validCoord(lat, lon) {
		noteRoutePointRefused("fix_offglobe", d.id)
		return // not a position on the globe (a corrupt frame); never put it in the path
	}
	n := len(d.path)
	if n > 0 && d.path[n-1][0] == lat && d.path[n-1][1] == lon {
		return
	}
	if n > 0 && m.routeFiller != nil && !d.lastFixAt.IsZero() {
		last := d.path[n-1]
		gap := at.Sub(d.lastFixAt)
		dist := haversineMeters(last[0], last[1], lat, lon)
		if gap > 10*time.Second && dist > 100 && dist < 50_000 {
			fillCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
			startedAt := time.Now()
			shape, err := m.routeFiller.RouteShape(fillCtx, last, [2]float64{lat, lon})
			elapsed := time.Since(startedAt)
			cancel()
			var bad interface {
				BadShape() bool
				ShapeKind() string
			}
			if errors.As(err, &bad) {
				noteRoutePointRefused("fill_"+bad.ShapeKind(), d.id)
			}
			if err != nil {
				// Warn, not Debug: a failed fill degrades the rendered
				// route to a straight line across the gap. elapsed_ms
				// distinguishes a timeout (near the 750ms budget) from a
				// fast upstream error.
				m.logger.Warn("route-fill failed",
					"vehicle", vehicleID,
					"gap", gap.Round(time.Second),
					"dist_m", int(dist),
					"elapsed_ms", elapsed.Milliseconds(),
					"err", err.Error())
			} else if len(shape) > 2 && !shapeValid(shape) {
				noteRoutePointRefused("fill_globe", d.id)
			} else if len(shape) > 2 {
				// Drop the first vertex (== last) and the last (== the
				// point we're about to append).
				d.path = append(d.path, shape[1:len(shape)-1]...)
			}
		}
	}
	d.path = append(d.path, [2]float64{lat, lon})
	d.lastFixAt = at
}

func (m *StateMonitor) runChargeCloseHook(row charges.Charge) {
	const hookTimeout = 30 * time.Second
	defer func() {
		if r := recover(); r != nil {
			m.logger.Warn("charge close hook panicked",
				"vehicle", row.VehicleID, "charge_id", row.ID, "panic", r)
		}
	}()
	hctx, cancel := context.WithTimeout(context.Background(), hookTimeout)
	defer cancel()
	hctx, ok := m.hookFence(hctx, row.VehicleID, func(c context.Context) { m.chargeCloseHook(c, row) })
	if !ok {
		return
	}
	m.chargeCloseHook(hctx, row)
}

// runDriveCloseHook invokes the configured DriveCloseHook with a
// detached context bounded by hookTimeout. Best-effort: panics and
// errors are caught/logged so a buggy hook can't crash the recorder.
func (m *StateMonitor) runDriveCloseHook(row drives.Drive) {
	const hookTimeout = 30 * time.Second
	defer func() {
		if r := recover(); r != nil {
			m.logger.Warn("drive close hook panicked",
				"vehicle", row.VehicleID, "drive_id", row.ID, "panic", r)
		}
	}()
	hctx, cancel := context.WithTimeout(context.Background(), hookTimeout)
	defer cancel()
	hctx, ok := m.hookFence(hctx, row.VehicleID, func(c context.Context) { m.driveCloseHook(c, row) })
	if !ok {
		return
	}
	m.driveCloseHook(hctx, row)
}

// handleChargeLifecycle is the charge-session analogue to
// handleDriveLifecycle. Must be called with m.sessMu held.
func (s *liveSessions) handleChargeLifecycle(curr, prev *State, m *StateMonitor, ctx context.Context) int64 {
	_ = prev // reserved, see handleDriveLifecycle.
	// Gate the session predicate on BOTH the negotiating state AND the
	// physical plug indicator. Rivian's charger_state field sticks at
	// 'charging_ready' / 'charging_active' for hours after a cable is
	// pulled — without the plug check a spurious post-unplug frame
	// opens a phantom session that then absorbs stale 25 kWh from
	// applyLiveSession's cache and runs for hours with a DROPPING SoC.
	// See v0.3.48 for the matching frontend gate.
	chargingNow := func() bool {
		c := isChargingCS(curr.ChargerState) && s.plugged(curr)
		// Some vehicles report charging_ready while driving and parked
		// unplugged (R2). Where that's so, charging_ready doesn't open a
		// charge; charging_active does. An open charge isn't affected.
		if c && s.charge == nil && curr.ChargerPowerKW <= 0 &&
			strings.EqualFold(strings.TrimSpace(curr.ChargerState), "charging_ready") && m.readyUnreliable(curr.VehicleID) {
			c = false
		}
		if s.stuck != nil && s.charge == nil {
			if strings.EqualFold(strings.TrimSpace(curr.ChargerState), s.stuck.state) && curr.BatteryLevelPct <= s.stuck.soc {
				c = false
				// Follow SoC down (it was driven, still stuck): the next
				// rise from here is a charge.
				s.stuck.soc = curr.BatteryLevelPct
			} else {
				s.stuck = nil // it moved on: a new charge may open
			}
		}
		return c
	}
	charging := chargingNow()
	// No plug indicator from vehicleState (an R2): an open charge counts
	// as plugged while its charging state lasts, so only this guard ends a
	// charge whose state stuck after the unplug, and it measures progress
	// (SoC up or a state change), since the merged power sticks too. A
	// Parallax plug status (ChargerStatusPx) doesn't lift that: if its
	// "connected" outlives the unplug, the progress guard still ends it.
	noPlugStatus := strings.TrimSpace(curr.ChargerStatus) == "" || curr.ChargerStatusPx

	// Stale-session guard. Force-close if too long has passed since
	// anything meaningful happened (SoC went up, power was above the
	// idle floor, or chargerState transitioned), OR SoC has dropped
	// since the last frame. The gap is measured against
	// lastMeaningfulAt — NOT endAt — so a session can't be kept open
	// by Rivian replaying sticky 'charging_ready' frames with no real
	// activity behind them.
	if charging && s.charge != nil {
		ref := s.charge.lastMeaningfulAt
		if noPlugStatus && !s.charge.lastProgressAt.IsZero() {
			ref = s.charge.lastProgressAt
		}
		if ref.IsZero() {
			ref = s.charge.startedAt
		}
		gap := curr.At.Sub(ref)
		socDrop := s.charge.endSoC - curr.BatteryLevelPct
		if gap > liveChargeMaxGap || socDrop > liveChargeMaxSoCDropPct {
			m.logger.Info("closing stale live charge",
				"vehicle", curr.VehicleID,
				"id", s.charge.id,
				"gap", gap.Round(time.Second),
				"soc_drop", socDrop,
				// No plug indicator (R2): the gap is since the last SoC
				// rise or state change (lastProgressAt), not power.
				"no_plug_status", noPlugStatus)
			s.charge.finalState = "abandoned"
			// Without a plug indicator the sticky frames since the last
			// progress weren't charging: end the row there, and take back
			// the energy and active time their sticky power integrated
			// (it would be billed on Money).
			if noPlugStatus && ref.After(s.charge.startedAt) && ref.Before(s.charge.endAt) {
				s.charge.endAt = ref
				s.charge.energyIntKWh, s.charge.activeSeconds = s.charge.progressKWh, s.charge.progressActiveSec
				s.charge.lastPowerAt, s.charge.lastPowerKW = time.Time{}, 0
			}
			m.upsertLiveCharge(ctx, curr.VehicleID, s.charge)
			if noPlugStatus {
				s.stuck = &stuckCharge{state: strings.TrimSpace(curr.ChargerState), soc: s.charge.endSoC}
			}
			s.charge = nil
			m.mu.Lock()
			delete(m.lastSession, curr.VehicleID)
			delete(m.chargeBond, curr.VehicleID)
			delete(m.lastSessionFor, curr.VehicleID)
			m.mu.Unlock()
			// Plugged-in-ness was judged with the charge open; judge it
			// again, or an R2's sticky frame reopens an empty charge at
			// once (with a plug indicator, as on an R1, nothing changes;
			// without one, s.stuck now holds the state off).
			charging = chargingNow()
		}
	}

	// Open new charge.
	if charging && s.charge == nil {
		// Resurrect-on-restart: if the charges store already has an
		// open live session for this vehicle (process was killed
		// mid-charge), reattach to it instead of minting a new ID.
		// Otherwise every restart orphans the previous row and opens
		// a duplicate `live_<vid>_c_<unix>`.
		if resumed := m.resumeOpenCharge(ctx, curr); resumed != nil {
			s.charge = resumed
			s.chargeCounter++
			s.charge.number = s.chargeCounter
			// Update end-state to the current frame so the resurrected
			// row advances forward on the next upsert. Monotonic-forward
			// only -- don't let the resumed row's persisted endAt be
			// regressed by a stale-clock frame.
			if curr.At.After(s.charge.endAt) {
				s.charge.endAt = curr.At
			}
			s.charge.markMeaningful(curr.At, curr.BatteryLevelPct, curr.ChargerPowerKW, curr.ChargerState)
			s.charge.endSoC = curr.BatteryLevelPct
			s.charge.noteState(curr.At, curr.ChargerState)
			s.charge.noteLimit(curr.ChargeTargetPct)
			if curr.ChargerPowerKW > s.charge.maxPower && curr.ChargerPowerKW <= maxLivePowerKW {
				s.charge.maxPower = curr.ChargerPowerKW
			}
			s.charge.accumulate(curr.At, curr.ChargerPowerKW, curr.BatteryLevelPct, m.PackKWhFor(curr.VehicleID))
			s.charge.noteProgress(curr.At)
			m.bondCharge(curr.VehicleID, s.charge.id)
			m.upsertLiveCharge(ctx, curr.VehicleID, s.charge)
			m.closeStaleOpenCharges(ctx, curr.VehicleID, s.charge.id)
			return s.charge.number
		}
		s.chargeCounter++
		s.charge = &liveCharge{
			id:               liveSessionID(curr.VehicleID, "c", curr.At),
			startedAt:        curr.At,
			number:           s.chargeCounter,
			startSoC:         curr.BatteryLevelPct,
			startOdoMi:       curr.OdometerKm * kmToMi,
			lat:              curr.Latitude,
			lon:              curr.Longitude,
			endAt:            curr.At,
			endSoC:           curr.BatteryLevelPct,
			finalState:       curr.ChargerState,
			lastMeaningfulAt: curr.At,
			lastProgressAt:   curr.At,
		}
		if curr.ChargerPowerKW > 0 && curr.ChargerPowerKW <= maxLivePowerKW {
			s.charge.maxPower = curr.ChargerPowerKW
		}
		s.charge.accumulate(curr.At, curr.ChargerPowerKW, curr.BatteryLevelPct, m.PackKWhFor(curr.VehicleID))
		s.charge.noteProgress(curr.At)
		s.charge.noteLimit(curr.ChargeTargetPct)
		m.bondCharge(curr.VehicleID, s.charge.id)
		m.upsertLiveCharge(ctx, curr.VehicleID, s.charge)
		m.closeStaleOpenCharges(ctx, curr.VehicleID, s.charge.id)
		return s.charge.number
	}

	// Charge ongoing: update running aggregates.
	if charging && s.charge != nil {
		if curr.ChargerPowerKW > s.charge.maxPower && curr.ChargerPowerKW <= maxLivePowerKW {
			s.charge.maxPower = curr.ChargerPowerKW
		}
		s.charge.markMeaningful(curr.At, curr.BatteryLevelPct, curr.ChargerPowerKW, curr.ChargerState)
		s.charge.accumulate(curr.At, curr.ChargerPowerKW, curr.BatteryLevelPct, m.PackKWhFor(curr.VehicleID))
		s.charge.noteProgress(curr.At)
		// endAt is monotonic-forward only — see the drive-lifecycle
		// branch above for the regressed-clock class this guards.
		if curr.At.After(s.charge.endAt) {
			s.charge.endAt = curr.At
		}
		s.charge.noteLimit(curr.ChargeTargetPct)
		s.charge.endSoC = curr.BatteryLevelPct
		s.charge.noteState(curr.At, curr.ChargerState)
		m.touchLiveCharge(ctx, curr.VehicleID, s.charge)
		return s.charge.number
	}

	// Close charge on terminal state.
	if !charging && s.charge != nil {
		// Pull the latest frame's SoC / timestamp / peak power into
		// the row before closing. Without this, a WS that goes silent
		// mid-session and reconnects only after the car has finished
		// charging (so the very first post-gap frame is already
		// charging_complete) closes the row with the pre-gap endSoC,
		// producing rows where energy_added is correct but endSoC
		// reflects the SoC from when the WS died, not the actual
		// final state. Mirrors the "charge ongoing" branch above.
		// endAt is monotonic-forward to defend against any
		// regressed-clock close frame.
		if curr.At.After(s.charge.endAt) {
			s.charge.endAt = curr.At
		}
		if curr.BatteryLevelPct > s.charge.endSoC {
			s.charge.endSoC = curr.BatteryLevelPct
		}
		if curr.ChargerPowerKW > s.charge.maxPower && curr.ChargerPowerKW <= maxLivePowerKW {
			s.charge.maxPower = curr.ChargerPowerKW
		}
		s.charge.noteLimit(curr.ChargeTargetPct)
		s.charge.accumulate(curr.At, curr.ChargerPowerKW, curr.BatteryLevelPct, m.PackKWhFor(curr.VehicleID))
		s.charge.finalState = curr.ChargerState
		s.charge.final = true // a rejected charge retries once more at close
		m.upsertLiveCharge(ctx, curr.VehicleID, s.charge)
		// Snapshot the row before the hook fires (same pattern as the
		// drive-close path) and decide whether to skip the hook for
		// phantom rows that upsertLiveCharge already filtered out.
		closedRow := m.liveChargeRow(curr.VehicleID, s.charge)
		phantom := s.charge.blip()
		if !phantom {
			m.mu.RLock()
			var sess *LiveSession
			if m.lastSessionFor[curr.VehicleID] == s.charge.id {
				sess = m.lastSession[curr.VehicleID]
			}
			m.mu.RUnlock()
			logChargeClose(m.logger, curr.VehicleID, closedRow, sess, s.charge)
		}
		// Still rejected after the close retry: no duplicate push.
		rejected := s.charge.rejected
		n := s.charge.number
		s.charge = nil
		// Drop the cached LiveSession so its fields (energy, active,
		// start_time, price) can't leak into the next session. The
		// applyLiveSession merger intentionally preserves non-zero
		// values across pushes to handle interleaved ChargingSession
		// and Parallax frames within one session — without this reset
		// those values stick across sessions too, and a spurious
		// "charging_ready" minutes later would inherit the prior
		// session's 25 kWh total and Active=true flag.
		m.mu.Lock()
		delete(m.lastSession, curr.VehicleID)
		delete(m.chargeBond, curr.VehicleID)
		delete(m.lastSessionFor, curr.VehicleID)
		m.mu.Unlock()
		// A session that moved no energy (a plug-in that only negotiated, then
		// unplugged) is not worth a "Charging complete · 0.0 kWh" push.
		if !phantom && !rejected && closedRow.EnergyAddedKWh >= chargeHookMinKWh {
			m.fireChargeCloseHook(closedRow)
		}
		return n
	}
	return 0
}

// sessionPredatesCharge reports evidence that a bonded session began well
// before the charge it's bonded to: it has run longer than the charge
// by more than 15 min and a quarter of the charge's age, or its start
// time is over 15 min before the charge's. Rivian's REST and replayed
// snapshots can describe the previous session; its price and charger
// flag must not land on this one. No evidence (no elapsed time, no
// parsable start) is not staleness.
func sessionPredatesCharge(sess *LiveSession, c *liveCharge) bool {
	if sess == nil || c == nil {
		return false
	}
	age := c.endAt.Sub(c.startedAt)
	if sess.TimeElapsedSeconds > 0 && time.Duration(sess.TimeElapsedSeconds)*time.Second > age+15*time.Minute+age/4 {
		return true
	}
	// The same slack for the start time: Rivolt can open a charge late
	// (a WS gap at plug-in, or an R2's charge opening only once power
	// flows), and a 3 h session opened 20 min late is still its own.
	if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(sess.StartTime)); err == nil &&
		t.Before(c.startedAt.Add(-(15*time.Minute + age/4))) {
		return true
	}
	return false
}

// sessionStartDelta is the bonded session's StartTime minus the
// charge's start (negative: the session began first); ok=false with no
// parsable StartTime. Logged at close to measure sessionPredatesCharge.
func sessionStartDelta(sess *LiveSession, c *liveCharge) (time.Duration, bool) {
	if sess == nil || c == nil {
		return 0, false
	}
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(sess.StartTime))
	if err != nil {
		return 0, false
	}
	return t.Sub(c.startedAt), true
}

// NetworkRivianAdventure is the display name the ledger and the charge
// map use for the Rivian Adventure Network.
const NetworkRivianAdventure = "Rivian Adventure Network"

// logChargeClose logs one line per closed charge: "dcfc session closed"
// (whether Rivian reported isRivianCharger, so the network rule's
// coverage can be measured) or "ac session closed". Both carry the
// bonded session's start_delta_s / elapsed_s and the
// sessionPredatesCharge verdict, so how often the freshness rule fires
// on real charges can be measured.
func logChargeClose(logger *slog.Logger, vehicleID string, row charges.Charge, sess *LiveSession, c *liveCharge) {
	if logger == nil {
		return
	}
	attrs := []any{"vehicle", vehicleID, "kwh", row.EnergyAddedKWh, "cost_source", row.CostSource, "network", row.Network,
		"session_bonded", sess != nil, "session_stale", sessionPredatesCharge(sess, c)}
	if d, ok := sessionStartDelta(sess, c); ok {
		attrs = append(attrs, "start_delta_s", int64(d.Seconds()))
	}
	if sess != nil && sess.TimeElapsedSeconds > 0 {
		attrs = append(attrs, "elapsed_s", sess.TimeElapsedSeconds, "age_s", int64(c.endAt.Sub(c.startedAt).Seconds()))
	}
	if IsDCFCSession(row.MaxPowerKW, row.EnergyAddedKWh, row.ActiveSeconds, row.EndedAt.Sub(row.StartedAt)) {
		seen, rivian := row.RivianCharger != nil, row.RivianCharger != nil && *row.RivianCharger
		logger.Info("dcfc session closed", append(attrs, "rivian_charger_seen", seen, "rivian_charger", rivian)...)
		return
	}
	logger.Info("ac session closed", attrs...)
}

// maybeRehydrate is the lazy-init path for sessions[vehicleID]. The
// first time we see a vehicle in this process (or after Unsubscribe
// cleared the rehydrated flag), it consults liveStateStore for a
// snapshot left behind by the previous lease owner. Stale snapshots
// (older than liveDriveMaxGap relative to the current frame) are
// dropped so a long-since-finished drive doesn't reattach.
//
// Caller holds sessMu.
func (m *StateMonitor) maybeRehydrate(vehicleID string, curr *State) *liveSessions {
	if m.liveStateStore == nil {
		return &liveSessions{}
	}
	if m.rehydrated[vehicleID] {
		return &liveSessions{}
	}
	m.rehydrated[vehicleID] = true

	loadCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	snap, ok, err := m.liveStateStore.Load(loadCtx, vehicleID)
	if err != nil {
		m.logger.Debug("livestate load failed", "vehicle", vehicleID, "err", err.Error())
		return &liveSessions{}
	}
	if !ok {
		return &liveSessions{}
	}

	// Drop snapshots whose drive/charge endAt is clearly stale. The
	// stale-session guards in handleDriveLifecycle / handleChargeLifecycle
	// would also catch this on the next frame, but throwing away the
	// expired half here keeps logs cleaner and prevents an old
	// driveCounter from leaking into a brand-new session.
	now := curr.At
	if snap.Drive != nil && now.Sub(snap.Drive.EndAt) > liveDriveMaxGap {
		snap.Drive = nil
	}
	if snap.Charge != nil && now.Sub(snap.Charge.EndAt) > liveChargeMaxGap {
		snap.Charge = nil
	}

	sess := liveSessionsFromSnapshot(snap)
	m.seedChargeEnergyFromRow(sess, curr)
	if sess.drive != nil || sess.charge != nil {
		m.logger.Info("live state rehydrated",
			"vehicle", vehicleID,
			"drive_open", sess.drive != nil,
			"charge_open", sess.charge != nil,
			"drive_counter", sess.driveCounter,
			"charge_counter", sess.chargeCounter)
	}
	return sess
}

// chargeEnergyFloorRatio is how far under the SoC-implied energy an AC charge's recorded energy may fall before the
// SoC-delta estimate replaces it. Healthy rows sit at or above 1.0 (the losses add to the pack's energy); a handoff
// that took part of the integral leaves less.
const chargeEnergyFloorRatio = 0.6

// chargeEnergyFloorMinSoC is the smallest SoC gain the floor trusts: under it a rounding step moves the estimate too much.
const chargeEnergyFloorMinSoC = 5.0

// ChargeWallToPackFactor is how much more energy the wall delivers than the pack gains, the charging losses: the
// median across clean AC charges (R1 and R2) is about 1.08. The estimate uses it so it does not understate; the repair
// of past rows uses the same factor when a vehicle has too few clean charges of its own.
const ChargeWallToPackFactor = 1.08

// chargeEnergyFloor returns the energy to record and whether the floor replaced it. Only an AC charge (peak under
// l2PowerThresholdKW, which has no Parallax total) with a known start SoC (a start of 0 is a failed seed, which would make the
// gain the whole end SoC), a rising SoC no higher than 100, a gain of at least chargeEnergyFloorMinSoC and a known pack.
// The replacement is the pack's gain times the charging-loss factor, not the bare pack gain.
func chargeEnergyFloor(energy, peakKW, startSoC, endSoC, packKWh float64) (float64, bool) {
	dSoC := endSoC - startSoC
	if peakKW <= 0 || peakKW >= l2PowerThresholdKW || startSoC <= 0 || endSoC > 100 || dSoC < chargeEnergyFloorMinSoC || packKWh <= 0 {
		return energy, false
	}
	pack := dSoC / 100 * packKWh
	if energy < chargeEnergyFloorRatio*pack {
		return pack * ChargeWallToPackFactor, true
	}
	return energy, false
}

// ChargeEnergyObserver is optionally implemented by the SleepObserver (main's metrics adapter): told once for each charge
// whose energy the floor replaced (rivolt_charge_energy_floor_total, no labels).
type ChargeEnergyObserver interface {
	OnChargeEnergyFloor()
}

// gapMaterialShare is the share of a charge's energy that, when credited across gaps, makes the energy an estimate: the
// row is marked energy_estimated (and its cost with it) like a floored one, with gap_kwh saying how much. Below it the
// credit is a rounding-sized part of a measured total and gap_kwh alone carries it. Gap credit does not feed the floor counter.
const gapMaterialShare = 0.10

func gapIsMaterial(gapKWh, energy float64) bool {
	return gapKWh > 0 && energy > 0 && gapKWh >= gapMaterialShare*energy
}

// noteEnergyFloor counts and logs a floored charge once, however many times its row is rebuilt. The log carries the vehicle id
// every line of the recorder carries, and the energies, never a place.
func (m *StateMonitor) noteEnergyFloor(vehicleID string, c *liveCharge, row charges.Charge, floored bool) {
	if !floored || !c.floorNoted.CompareAndSwap(false, true) {
		return
	}
	m.mu.RLock()
	obs := m.sleepObserver
	m.mu.RUnlock()
	if o, ok := obs.(ChargeEnergyObserver); ok {
		o.OnChargeEnergyFloor()
	}
	if m.logger != nil {
		m.logger.Warn("charge energy replaced by an estimate from the SoC gain (the integral had lost energy)",
			"vehicle", vehicleID, "id", c.id, "kwh", row.EnergyAddedKWh, "active_s", c.activeSeconds,
			"soc_gain", c.endSoC-c.startSoC, "integral_kwh", c.energyIntKWh, "gap_kwh", c.gapKWh,
			"clamped_s", int(c.clampedSeconds), "resumes", c.resumes)
	}
}

// seedChargeEnergyFromRow lifts a rehydrated charge's energy to what its stored row already holds. A snapshot an older
// pod wrote carries no energy integral (it restarted at 0 on every handoff), but the open row has been upserted with
// the running total all along; the larger of the two stands. Best-effort: with no store or no matching open row the
// snapshot's value stands.
func (m *StateMonitor) seedChargeEnergyFromRow(sess *liveSessions, curr *State) {
	if sess == nil || sess.charge == nil || m.chargesStore == nil || curr == nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	row, err := m.chargesStore.LatestOpenLive(rctx, curr.VehicleID)
	if err != nil || row == nil || row.ID != sess.charge.id {
		return
	}
	if row.EnergyAddedKWh > sess.charge.energyIntKWh {
		sess.charge.energyIntKWh, sess.charge.progressKWh = row.EnergyAddedKWh, row.EnergyAddedKWh
	}
	if row.GapKWh > sess.charge.gapKWh {
		sess.charge.gapKWh = row.GapKWh
	}
	sess.charge.resumes++
	if row.ActiveSeconds > sess.charge.activeSeconds {
		sess.charge.activeSeconds, sess.charge.progressActiveSec = row.ActiveSeconds, row.ActiveSeconds
	}
}

// persistLiveState saves the current accumulator snapshot to the
// LiveStateStore. Best-effort: storage failures are logged at debug
// and never propagated. Should be called after every WS-driven
// lifecycle pass so a pod restart between frames can rehydrate from
// the latest snapshot. Caller MUST NOT hold sessMu — Save can issue
// a network round-trip and we don't want to serialise frames across
// vehicles behind it.
func (m *StateMonitor) persistLiveState(vehicleID string, snap LiveStateSnapshot) {
	if m.liveStateStore == nil {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rctx, ok := m.redisCtx(saveCtx, vehicleID)
	if !ok {
		return
	}
	if err := m.liveStateStore.Save(rctx, vehicleID, snap, LiveStateTTL); errors.Is(err, fence.ErrFenced) {
		m.fenced("redis", vehicleID) // a newer owner has saved: this pod is the stale one
	} else if err != nil {
		m.logger.Debug("livestate save failed", "vehicle", vehicleID, "err", err.Error())
	}
}

// liveDriveRow builds a drives.Drive value from the in-memory
// accumulator. Used by upsertLiveDrive on every WS frame to refresh
// the row, and by the D→P close path to hand a stable copy to any
// post-close hook (weather fetch, etc.) without exposing liveDrive
// across package boundaries.
func (m *StateMonitor) liveDriveRow(vehicleID string, d *liveDrive) drives.Drive {
	avg := 0.0
	if d.speedN > 0 {
		avg = d.sumSpeed / float64(d.speedN)
	}
	distance := driveDistanceMi(d)
	// Pack-side energy consumed, derived from SoC delta × usable pack
	// capacity. Same fallback the live /api/drive-live snapshot uses.
	var energy float64
	if socUsed := d.startSoC - d.endSoC; socUsed > 0 {
		if pack := m.PackKWhFor(vehicleID); pack > 0 {
			energy = socUsed / 100.0 * pack
		}
	}
	routeEnc, skipped := encodePolylineSkipped(d.path)
	if skipped > 0 {
		// The path guards should have kept these out; the encoder's last line caught them (counted as encode_skip).
		m.logger.Warn("route point refused", "where", "encode_skip", "drive_id", d.id, "points", skipped)
	}
	row := drives.Drive{
		ID:              d.id,
		VehicleID:       vehicleID,
		StartedAt:       d.startedAt,
		EndedAt:         d.endAt,
		StartSoCPct:     d.startSoC,
		EndSoCPct:       d.endSoC,
		StartOdometerMi: d.startOdoMi,
		EndOdometerMi:   d.endOdoMi,
		DistanceMi:      distance,
		StartLat:        d.startLat,
		StartLon:        d.startLon,
		EndLat:          d.endLat,
		EndLon:          d.endLon,
		MaxSpeedMph:     d.maxSpeed,
		AvgSpeedMph:     avg,
		EnergyUsedKWh:   energy,
		Source:          "live",
		RoutePolyline:   routeEnc,
		Trailer:         d.trailer.result(d.endAt),
		// Whether the drive moved without the truck reporting where it was; the live row sets and clears it (drives.Upsert).
		LocationUnavailable: d.locationUnavailable(),
		// Open until the closing upsert: what a pod that takes the vehicle over without the Redis snapshot finds (resumeOpenDrive).
		Open: !d.final,
	}
	trimDrive(&row, d.trim, m.PackKWhFor(vehicleID))
	return row
}

func (m *StateMonitor) upsertLiveDrive(ctx context.Context, vehicleID string, d *liveDrive) {
	if d == nil {
		return
	}
	d.touch.mark(liveTouchNow.Load()())
	if m.catchup != nil {
		// This write supersedes any buffered in-session row.
		m.catchup.forgetDrive(vehicleID, d.id)
	}
	if d.noMotionGhost() {
		m.noteGhostDrive(d) // a gear shift that moved nothing: counted at its close, never written (ghost_drive.go)
		return
	}
	if m.drivesStore == nil {
		return
	}
	// Phantom-drive guard, mirroring upsertLiveCharge. A drive with zero
	// wall-clock duration AND zero SoC / odometer delta is a single sticky
	// gear frame that opened and closed in the same tick — not a real drive.
	// Real drives advance endAt within seconds of opening, so the periodic
	// upsert path picks up the row on the next frame regardless.
	if !d.endAt.After(d.startedAt) && d.endSoC == d.startSoC && d.endOdoMi == d.startOdoMi {
		return
	}
	if d.motionPhantom() {
		return // motion the odometer never confirmed (motion_drive.go)
	}
	if d.rejected && !m.prepareRejectedDrive(ctx, vehicleID, d) {
		return
	}
	row := m.liveDriveRow(vehicleID, d)
	wctx, st := m.fenceState(ctx, vehicleID, "drives")
	switch st {
	case fence.Lost:
		return // not ours any more; the coordinator is stopping this vehicle
	case fence.Warming:
		// Taken from a pod that did not release it: wait out the warm-up before the first write. The
		// open session writes again on its next frame; a drive that closes in the window is written
		// once, here, when it ends.
		if d.final {
			m.afterWarmUp(vehicleID, func(c context.Context) error { return m.drivesStore.Upsert(c, row) }, "drives")
		}
		return
	}
	if err := m.drivesStore.Upsert(wctx, row); err != nil {
		if errors.Is(err, fence.ErrFenced) {
			m.fenced("drives", vehicleID)
			return
		}
		if sessionOverlapRejected(err) {
			if !d.rejected {
				m.logger.Warn("live drive rejected: overlaps another live drive for this vehicle (duplicate recorder?); retrying with a trimmed start",
					"vehicle", vehicleID, "id", d.id, "err", err.Error())
			}
			d.rejected, d.rejectedAt = true, m.clock()
			return
		}
		m.noteWriteFailure("drive_upsert", vehicleID, d.id, err)
		return
	}
	if d.rejected {
		d.rejected = false
		m.logger.Info("rejected live drive written after the overlapping one", "vehicle", vehicleID, "id", d.id, "from", row.StartedAt)
	}
}

// Blip bounds: a session shorter than liveChargeBlipMax that moved the battery less than
// liveChargeBlipSoC points was never a charge, whatever its sticky power and energy fields say
// (cached values from the previous session ride along on those frames: blips in prod carry up to
// 0.5 kWh and a 400 kW "peak").
const (
	liveChargeBlipMax = 20 * time.Second
	liveChargeBlipSoC = 0.5
)

// blip reports whether the session, as it stands, is a blip (see liveChargeBlipMax). A zero-length
// session with no SoC change, the same-tick case the guard always covered, is one. A real charge is
// not: it advances SoC by half a point within seconds or runs past the bound, and the guard is
// evaluated again on every write, so it is recorded from then on.
func (c *liveCharge) blip() bool {
	return c.endAt.Sub(c.startedAt) < liveChargeBlipMax && math.Abs(c.endSoC-c.startSoC) < liveChargeBlipSoC
}

func (m *StateMonitor) upsertLiveCharge(ctx context.Context, vehicleID string, c *liveCharge) {
	if c == nil {
		return
	}
	c.touch.mark(liveTouchNow.Load()())
	if m.catchup != nil {
		m.catchup.forgetCharge(vehicleID, c.id)
	}
	if m.chargesStore == nil {
		return
	}

	// Phantom-charge guard. A session with zero wall-clock duration AND
	// zero SoC delta is by definition not a charge: it's a single sticky
	// chargerState frame that opened and closed in the same tick. Real
	// charges advance one of the two within seconds (the open frame is
	// zero-delta too, but the very next ongoing frame moves endAt). Skip
	// the upsert so neither the open nor the same-tick close path can
	// persist a 0m / 70%→70% row. See v0.10.x phantom-charges incident.
	// The same guard covers the blip that is not same-tick: a wake from sleep makes the first
	// vehicleState frame replay the charger state from before the sleep ("charging_active" on a
	// truck that finished at 80 % hours ago), the next frame, a second later, says complete, and the
	// session closes after 1.6 s having moved nothing: 238 of the 240 charges under 20 s in prod
	// are such blips, one per wake on a plugged-in truck (see liveCharge.blip).
	if c.blip() {
		return
	}

	if c.rejected && !m.prepareRejectedCharge(ctx, vehicleID, c) {
		return
	}
	row := m.liveChargeRow(vehicleID, c)
	wctx, st := m.fenceState(ctx, vehicleID, "charges")
	switch st {
	case fence.Lost:
		return // not ours any more; the coordinator is stopping this vehicle
	case fence.Warming:
		// Taken from a pod that did not release it: wait out the warm-up before the first write. The
		// open session writes again on its next frame; a charge that closes in the window is written
		// once, here, when it ends (its energy is in the row built now, not lost).
		if c.final {
			m.afterWarmUp(vehicleID, func(fc context.Context) error { return m.chargesStore.Upsert(fc, row) }, "charges")
		}
		return
	}
	if err := m.chargesStore.Upsert(wctx, row); err != nil {
		if errors.Is(err, fence.ErrFenced) {
			m.fenced("charges", vehicleID)
			return
		}
		if sessionOverlapRejected(err) {
			if !c.rejected {
				m.logger.Warn("live charge rejected: overlaps another live charge for this vehicle (duplicate recorder?); retrying with a trimmed start",
					"vehicle", vehicleID, "id", c.id, "err", err.Error())
			}
			c.rejected, c.rejectedAt = true, m.clock()
			return
		}
		m.noteWriteFailure("charge_upsert", vehicleID, c.id, err)
		return
	}
	if c.rejected {
		c.rejected = false
		m.logger.Info("rejected live charge written after the overlapping one", "vehicle", vehicleID, "id", c.id, "from", row.StartedAt)
	}
}

// liveChargeRow folds the in-flight liveCharge accumulator + any
// bonded LiveSession push into a persistable charges.Charge row.
// Extracted so the post-close hook can snapshot the same shape that
// upsertLiveCharge writes without having to re-implement the merge.
func (m *StateMonitor) liveChargeRow(vehicleID string, c *liveCharge) charges.Charge {
	return m.buildChargeRow(vehicleID, c, false)
}

// buildChargeRow is liveChargeRow. With peer set it is the read-only view a pod that does not stream the vehicle takes of the
// owner's charge (rebuilt from a snapshot): it ignores this pod's own cached Rivian session, which can be a previous plug-in's,
// stops after the energy, peak and place (no pricing), and does not touch the energy-floor counter or log, whose once-per-charge
// guard lives on the instance a snapshot read rebuilds every time.
func (m *StateMonitor) buildChargeRow(vehicleID string, c *liveCharge, peer bool) charges.Charge {
	// Prefer real metrics from Rivian's live session feed when we
	// have them. As of v0.3.6 this map is populated by BOTH the REST
	// chargingSessionPoller (Rivian chargers / select DC fast) and
	// the WebSocket ChargingSession subscription (every session type
	// including home AC / L1 / L2), so for an active charge we
	// generally have pushed totals within seconds of the session
	// starting.
	m.mu.RLock()
	liveSess := m.lastSession[vehicleID]
	bondedTo := m.lastSessionFor[vehicleID]
	m.mu.RUnlock()

	// Bond check. The cached LiveSession is only credited to this
	// charge when applyLiveSession stamped it with this charge's id
	// at the time of the push. Anything else -- a stale Parallax
	// replay arriving between sessions, a frame received before
	// chargeBond was set on session open, or a frame from a previous
	// charge that lingered in the cache -- gets dropped here so its
	// TotalChargedEnergyKWh / RangeAddedKm / PowerKW can't leak into
	// the wrong row. Replaces an earlier StartTime-proximity filter
	// that silently passed empty/invalid StartTime values from the
	// Parallax feed (root cause of the v0.17.x phantom charge
	// incident: stale 4.10 kWh inherited by a 3.5s chargerState
	// glitch session).
	if liveSess != nil && bondedTo != c.id {
		liveSess = nil
	}
	if peer {
		liveSess = nil
	}

	var energy, milesAdded, maxPower float64
	if c.maxPower <= maxLivePowerKW {
		maxPower = c.maxPower
	}
	if liveSess != nil && liveSess.Active {
		if liveSess.PowerKW > maxPower && liveSess.PowerKW <= maxLivePowerKW {
			maxPower = liveSess.PowerKW
		}
		// A session total is credited only with power behind it: the
		// cloud replays a finished session's snapshot (its total, marked
		// active) on every resubscribe, and with nothing drawing a
		// replayed 36.8 kWh used to land on a 0 kW plugged-in charge.
		// Nor when the session began well before this charge:
		// Parallax's charge breakdown counts per plug-in, so a car left
		// plugged in for days reports the whole plug-in's running total
		// (69.9 kWh at 75 h, seeded into 2-s charges).
		if maxPower > 0 && !sessionPredatesCharge(liveSess, c) {
			if liveSess.TotalChargedEnergyKWh > energy {
				energy = liveSess.TotalChargedEnergyKWh
				if c.baselineKWh > 0 {
					energy = m.resumedEnergy(vehicleID, c, liveSess)
				}
			}
			if liveSess.RangeAddedKm > 0 {
				milesAdded = liveSess.RangeAddedKm * kmToMi
			}
		}
	}

	// L2 energy: trapezoidal integral of chargerPowerKW × wall-clock.
	// Parallax never emits TotalChargedEnergyKWh for AC home sessions,
	// but vehicleState pushes chargerPowerKW frame-by-frame the entire
	// time. Gated on peak power < l2PowerThresholdKW so a DCFC session
	// that's transiently missing Parallax energy doesn't get its
	// rolling integral (which would lag the true delivered kWh
	// because of frame-cadence undersampling at high power) onto the
	// row instead of Rivian's authoritative number.
	if energy == 0 && c.maxPower > 0 && c.maxPower < l2PowerThresholdKW && c.energyIntKWh > 0 {
		energy = c.energyIntKWh
	}

	// SoC-delta last resort. If neither Parallax nor the live integral
	// produced an energy reading (e.g. session opened on a frame whose
	// power was already 0, or pack-only events), back into kWh from
	// the SoC delta times the per-vehicle pack capacity. Without this
	// the row lands with max_power_kw set but energy_added_kwh / cost
	// NULL, which surfaced as "charging is broken" on the UI.
	if energy == 0 {
		dSoC := c.endSoC - c.startSoC
		if dSoC > 0 {
			if pack := m.PackKWhFor(vehicleID); pack > 0 {
				energy = dSoC / 100.0 * pack
			}
		}
	}

	// Integral-lost floor (AC only). The integral can lose energy a restart or a handoff took (this happened on prod: every
	// pod handoff mid-charge zeroed it). An AC charge whose energy is far under what its SoC gain implies is
	// understated, so the SoC-delta estimate stands in. Pack energy under-counts wall energy by the charging losses
	// (about 8 %), so this errs low, never high.
	// Only on the closing build: the mark is sticky, and a transient mid-charge dip (an SoC step before its energy) must not
	// mark a charge that ends up metered. An open row shows its live energy.
	energyEstimated := false
	// The credited gap energy rides on the row while the energy is the integral's; a floored (replaced) energy
	// has no gap part of its own.
	gapKWh := math.Min(c.gapKWh, energy)
	if closing := c.final || !charges.IsOpenLiveFinalState(c.finalState); closing && maxPower > 0 {
		energy, energyEstimated = chargeEnergyFloor(energy, maxPower, c.startSoC, c.endSoC, m.PackKWhFor(vehicleID))
		if energyEstimated {
			gapKWh = 0
		}
	}

	// Physical plausibility cap (L2/home only). Delivered energy can
	// never exceed peak observed power × elapsed time. Rivian's Parallax
	// feed reports TotalChargedEnergyKWh cumulatively since the cable was
	// plugged in, so a brief top-up fragment — the car reaches
	// charging_complete, does a short charging_active cycle, then
	// completes again, opening a fresh session — would otherwise inherit
	// the whole plug-in's total (e.g. 68 kWh credited to a 10-min 7.5 kW
	// session). When the chosen energy exceeds the physical ceiling on an
	// L2 session, prefer the observed-power integral (accurate at these
	// rates), then the SoC-delta, then the ceiling. Scoped to L2 because
	// at DCFC the integral undersamples (frame cadence) and the Parallax
	// total is authoritative and per-stop, not fragmented.
	//
	// Every session is capped, not just L2: a stale or replayed total
	// on any charge can't exceed what the observed peak could deliver.
	// At DC fast the frame cadence undersamples the peak, hence the
	// wider margin there.
	if maxPower > 0 {
		if hours := c.endAt.Sub(c.startedAt).Hours(); hours > 0 {
			margin := 1.15
			if maxPower >= l2PowerThresholdKW {
				margin = 1.5
			}
			physCap := maxPower * hours * margin
			if energy > physCap {
				socDeltaKWh := 0.0
				if dSoC := c.endSoC - c.startSoC; dSoC > 0 {
					if pack := m.PackKWhFor(vehicleID); pack > 0 {
						socDeltaKWh = dSoC / 100.0 * pack
					}
				}
				switch {
				case c.energyIntKWh > 0 && c.energyIntKWh <= physCap:
					energy = c.energyIntKWh
				case socDeltaKWh > 0 && socDeltaKWh <= physCap:
					energy = socDeltaKWh
				default:
					energy = physCap
				}
			}
		}
	}

	// Session average = energy delivered ÷ wall-clock duration. Folds
	// in ramp-up, taper, and any idle gaps. Cap at maxLivePowerKW
	// because a stale TotalChargedEnergyKWh leaking into a very
	// short same-tick session produced 25000+ kW averages on
	// charge rows in the past.
	avg := 0.0
	if hours := c.endAt.Sub(c.startedAt).Hours(); hours > 0 && energy > 0 {
		avg = energy / hours
		if avg > maxLivePowerKW {
			avg = maxLivePowerKW
		}
	}
	// With no power observed, the average (from the SoC delta) stands
	// in for the peak, but only at AC rates: a short session with a
	// jumpy SoC must not come out looking like a DC fast charge.
	if maxPower == 0 && avg > 0 && avg < l2PowerThresholdKW {
		maxPower = avg
	}

	row := charges.Charge{
		ID:              c.id,
		VehicleID:       vehicleID,
		StartedAt:       c.startedAt,
		EndedAt:         c.endAt,
		StartSoCPct:     c.startSoC,
		EndSoCPct:       c.endSoC,
		EnergyAddedKWh:  energy,
		EnergyEstimated: energyEstimated || gapIsMaterial(gapKWh, energy),
		GapKWh:          gapKWh,
		MilesAdded:      milesAdded,
		MaxPowerKW:      maxPower,
		AvgPowerKW:      avg,
		FinalState:      c.finalState,
		Lat:             c.lat,
		Lon:             c.lon,
		Source:          "live",
		ActiveSeconds:   c.activeSeconds,
	}
	if c.limitPct > 0 {
		v := c.limitPct
		row.ChargeLimitPct = &v
	}
	// Parallax-only thermal breakdown. Only set when the live session
	// has actually reported a thermal_kwh value (>0) — otherwise leave
	// nil so legacy / non-Parallax paths don't synthesize fake zeros.
	if liveSess != nil && liveSess.ThermalKWh > 0 {
		v := liveSess.ThermalKWh
		row.ThermalKWh = &v
	}
	// What Rivian says about the session (its own charger, its price)
	// belongs to this charge only if the session is this charge's:
	// the cached session can still be the previous one.
	stale := sessionPredatesCharge(liveSess, c)
	if liveSess != nil && !stale && liveSess.RivianChargerKnown {
		v := liveSess.IsRivianCharger
		row.RivianCharger = &v
	}
	if peer {
		m.mu.RLock()
		homeNow := m.homeLookup
		m.mu.RUnlock()
		row.Place = PlaceOf(row.Lat, row.Lon, homeNow)
		return row
	}
	// Snapshot cost. Rivian-reported RAN / Wall Charger prices win
	// (they're the real billed amount). A DC fast charge Rivian didn't
	// bill (Tesla, Electrify America, ...) is priced at the network
	// rate of the station it happened at; anything slower uses the
	// user's home $/kWh rate. Persisting means future rate changes
	// don't retroactively rewrite history; CostSource records which.
	if liveSess != nil && !stale && liveSess.CurrentPrice != "" {
		if cost, err := strconv.ParseFloat(liveSess.CurrentPrice, 64); err == nil && cost > 0 {
			row.Cost = cost
			row.Currency = liveSess.CurrentCurrency
			row.CostSource = CostSourceRivian
			// The billing network when the session names it, so the
			// charge map labels a Rivian-billed stop by its network
			// instead of the nearest charger's brand. Never guessed from
			// "Rivian-billed" alone: Rivian can bill other networks too.
			// Rivian's own charger at DC fast speed is the Rivian
			// Adventure Network; at AC it could be a Waypoints or Wall
			// Charger, so that stays unnamed.
			row.Network = strings.TrimSpace(liveSess.Network)
			if row.Network == "" && liveSess.RivianChargerKnown && liveSess.IsRivianCharger &&
				IsDCFCSession(row.MaxPowerKW, energy, row.ActiveSeconds, row.EndedAt.Sub(row.StartedAt)) {
				row.Network = NetworkRivianAdventure
			}
			if energy > 0 {
				row.PricePerKWh = cost / energy
			}
		}
	}
	if row.Cost == 0 && energy > 0 {
		m.mu.RLock()
		set := PriceSettings{Home: m.priceLookup, DCFC: m.dcfcPrice, Detect: m.dcfcDetect, Estimate: m.dcfcEstimate, HomeLoc: m.homeLookup}
		m.mu.RUnlock()
		PriceUnbilled(&row, set, &c.net)
	}
	// Snapshot where it happened (migration 0044) so the ledger keeps
	// classifying it the same way if the user later moves home.
	m.mu.RLock()
	homeNow := m.homeLookup
	m.mu.RUnlock()
	row.Place = PlaceOf(row.Lat, row.Lon, homeNow)
	trimCharge(&row, c.trim)
	m.noteEnergyFloor(vehicleID, c, row, energyEstimated)
	return row
}

// isDrivingGear is true for any non-park gear. Empty ("") is treated
// as parked so a missing/unknown value doesn't spuriously open a
// drive session on startup.
// DCFCMinKW is the session peak power at which a charge counts as DC
// fast charging — the same line analytics.DefaultParams draws for the
// Fast bucket (no AC L2 hardware exceeds ~22 kW).
const DCFCMinKW = 50.0

// DCFCMinEffectiveKW is the energy-over-charging-time floor a session
// must also clear. Recorded peaks glitch: prod has 15-hour home L2
// sessions with a single "145 kW" sample. Real DC fast charging
// averages well above any AC charger's ~11-19 kW.
const DCFCMinEffectiveKW = 20.0

// DCFCMinKWh is the least energy a session must deliver to count as DC
// fast charging. A few-second fragment of a home session can carry a
// spurious high-kW sample, and over 4 s even 0.12 kWh averages ~110 kW
// (seen on preview), so the effective-power test alone can't reject it.
// A real fast-charging stop delivers tens of kWh; anything under 1 kWh
// isn't worth pricing as one.
const DCFCMinKWh = 1.0

// IsDCFCSession reports whether a charge was DC fast charging: peak at
// or above DCFCMinKW, at least DCFCMinKWh delivered, AND energy divided
// by active charging time (wall span when that's unknown) at or above
// DCFCMinEffectiveKW.
func IsDCFCSession(peakKW, energyKWh, activeSeconds float64, span time.Duration) bool {
	if peakKW < DCFCMinKW || energyKWh < DCFCMinKWh {
		return false
	}
	secs := activeSeconds
	if secs <= 0 {
		secs = span.Seconds()
	}
	if secs <= 0 {
		return false
	}
	return energyKWh/(secs/3600) >= DCFCMinEffectiveKW
}

// HomeRadiusM is how far from the saved home location a charge can start
// and still count as charging at home. Shared with the ledger so the
// recorder's pricing and the Money tab's Home/Away agree.
const HomeRadiusM = 250.0

// AwayFromHome reports whether (lat, lon) is known to be more than
// HomeRadiusM from the saved home location. False when either the home
// location or the position is unknown.
func AwayFromHome(lat, lon float64, home HomeLookup) bool {
	return PlaceOf(lat, lon, home) == PlaceAway
}

// Values of charges.Charge.Place (migration 0044).
const (
	PlaceHome = "home"
	PlaceAway = "away"
)

// PlaceOf classifies (lat, lon) against the saved home location:
// PlaceHome within HomeRadiusM, PlaceAway beyond it, "" when either the
// home location or the position is unknown.
func PlaceOf(lat, lon float64, home HomeLookup) string {
	if home == nil || (lat == 0 && lon == 0) {
		return ""
	}
	hLat, hLon, ok := home()
	if !ok {
		return ""
	}
	if haversineMeters(hLat, hLon, lat, lon) > HomeRadiusM {
		return PlaceAway
	}
	return PlaceHome
}

// applyDCFCEstimate prices row at a typical public price (cost_source
// observed_estimate) when est has one for the session's date. The charge
// keeps no rate of the user's: the estimate is replaced by their rate, by
// a receipt, or by their own price.
func applyDCFCEstimate(row *charges.Charge, energy float64, est DCFCEstimator, slug string) {
	e, ok := est(slug, row.Lat, row.Lon, row.StartedAt)
	if !ok || e.Rate <= 0 {
		return
	}
	row.PricePerKWh = e.Rate
	row.Currency = e.Currency
	row.Cost = e.Rate * energy
	row.CostSource = CostSourceObservedEstimate
	row.Network = e.Network
	row.EstimateMonth, row.EstimateURL = e.Month, e.URL
}

// Values of charges.Charge.CostSource (migration 0040).
const (
	CostSourceRivian           = "rivian"
	CostSourceHomeRate         = "home_rate"
	CostSourceNetworkEstimate  = "network_estimate"
	CostSourceObservedEstimate = "observed_estimate"
	CostSourceUser             = "user"
)

func isDrivingGear(g string) bool {
	switch strings.ToUpper(strings.TrimSpace(g)) {
	case "D", "R", "N":
		return true
	}
	return false
}

// isChargingCS reports whether a Rivian chargerState string indicates
// an ongoing charging session. Matches home-assistant-rivian's charging
// sensor logic: anything with "charging_" prefix except terminal
// states. charging_ready counts because the car is physically plugged
// in and negotiating — power will come next.
func isChargingCS(s string) bool {
	v := strings.ToLower(strings.TrimSpace(s))
	if v == "" {
		return false
	}
	switch v {
	case "charger_disconnected", "charging_complete", "charging_user_stopped",
		"charging_station_err", "charging_user_stoppe",
		// Plugged in, waiting for a scheduled start: no energy flows.
		// It used to open a live charge that the charging-session feed's
		// replay of the previous session's total then filled (eleven
		// 36.8 kWh copies at 0 kW in one night, 01-000000003 Jul 13);
		// the real session opens on charging_active.
		"charging_scheduled":
		return false
	}
	return strings.HasPrefix(v, "charging_") || v == "waiting_on_charger"
}

// IsChargingState reports whether a charger_state means energy is flowing (or the
// truck is waiting on the charger), the same test the recorder opens a charge on.
func IsChargingState(chargerState string) bool { return isChargingCS(chargerState) }

// plugged reports whether the cable is connected for the lifecycle.
// Rivian's chargerStatus says so when the vehicle reports it. An R2
// never does (charger_status is empty on every R2 row), so there a
// charging state that only exists with power flowing stands in:
// charging_active or charging_connecting with power above zero, or
// with a charge already open (a 0 kW pause mid-session doesn't split
// it). charging_ready alone never counts: an R2 reports it while
// driving and parked unplugged. Leaving those states (charging_complete,
// charging_ready, disconnected) reads as unplugged, which closes the
// charge as before. Must be called with m.sessMu held.
func (s *liveSessions) plugged(curr *State) bool {
	return chargerPlugged(curr, s.charge != nil)
}

// chargerPlugged is plugged for a frame alone: chargeOpen says a charge is already open for the vehicle (a
// 0 kW pause mid-session doesn't unplug it). The stale-charge janitor asks it with false (see stillChargingFrame).
func chargerPlugged(curr *State, chargeOpen bool) bool {
	if strings.TrimSpace(curr.ChargerStatus) != "" {
		// A Parallax status (R2) that says unplugged or fault doesn't
		// overrule the power inference below: a wrong reading must not
		// keep a charging car from recording.
		if !curr.ChargerStatusPx || isPluggedCS(curr.ChargerStatus) {
			return isPluggedCS(curr.ChargerStatus)
		}
	}
	switch strings.ToLower(strings.TrimSpace(curr.ChargerState)) {
	case "charging_active", "charging_connecting":
		return curr.ChargerPowerKW > 0 || chargeOpen
	}
	return false
}

// isPluggedCS reports whether Rivian's chargerStatus field indicates
// the cable is physically connected. Anything starting with
// 'chrgr_sts_connected' means plugged in (charging or negotiating);
// 'chrgr_sts_not_connected' (and the empty string) means unplugged.
func isPluggedCS(s string) bool {
	v := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(v, "chrgr_sts_connected")
}

// liveSessionID builds a deterministic ID for a live-derived drive or
// charge so re-upserts against the same session collapse to one row.
// Keyed on the session start timestamp (Unix seconds) so a restarted
// process that rehydrates from cache can't create a duplicate as long
// as it sees the same start time.
func liveSessionID(vehicleID, kind string, t time.Time) string {
	return fmt.Sprintf("live_%s_%s_%d", vehicleID, kind, t.UTC().Unix())
}

// resumeOpenCharge looks for a live-sourced charge row for this
// vehicle that the recorder left in an open (non-terminal) state —
// typically because the process was killed mid-session. Returns the
// rehydrated liveCharge accumulator on hit, nil on miss (including
// store errors, since failing to reattach just falls through to
// opening a new session).
//
// Only charges that started within the last 24h are considered — an
// older open row is almost certainly a recorder bug or a genuinely
// lost session we shouldn't keep appending to.
func (m *StateMonitor) resumeOpenCharge(ctx context.Context, curr *State) *liveCharge {
	if m.chargesStore == nil || curr == nil {
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, 1*time.Second)
	defer cancel()
	row, err := m.chargesStore.LatestOpenLive(rctx, curr.VehicleID)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			m.logger.Debug("charge resume lookup failed", "vehicle", curr.VehicleID, "err", err.Error())
		}
		return nil
	}
	if row == nil || m.since(row.StartedAt) > 24*time.Hour {
		return nil
	}
	// A restart or a handoff leaves a gap of seconds to minutes. A row whose last write is older than the stale gap is not
	// this charge: the truck was unplugged, drove and plugged in again, and Rivian's session total restarts at a plug-in,
	// so resuming would replace the row's energy with the new plug-in's total (the first part lost) and glue two charges
	// and the drive between them into one row. closeStaleOpenCharges retires the old row once the new charge opens.
	if !curr.At.IsZero() && curr.At.Sub(row.EndedAt) > liveChargeMaxGap {
		m.logger.Info("not resuming an open charge row: its last write is older than the stale gap",
			"vehicle", curr.VehicleID, "id", row.ID, "last_write_age", curr.At.Sub(row.EndedAt).Round(time.Second))
		return nil
	}
	c := liveChargeFromRow(row)
	m.logger.Info("resumed open charge from DB",
		"vehicle", curr.VehicleID,
		"id", row.ID,
		"started_at", row.StartedAt,
		"age", m.since(row.StartedAt).Round(time.Second),
		// What the resumed integral starts from, to tell a lost total from a lost stretch afterwards.
		"row_kwh", row.EnergyAddedKWh, "row_active_s", row.ActiveSeconds, "row_gap_kwh", row.GapKWh)
	return c
}

// liveChargeFromRow rebuilds the in-memory charge accumulator from the open
// row a restart left behind. The row's persisted energy seeds the energy
// integral: without it the integral restarted at zero, and a charge that was
// resumed mid-way finished with only the energy delivered after the restart
// (an L2 charge resumed at 83% of a 31 to 90% charge was recorded as 8.7 kWh
// instead of ~77, and every deploy during a charge did the same on prod).
// limitFromRow is the charge limit a stored row carries (0 when it has none).
func limitFromRow(row *charges.Charge) float64 {
	if row.ChargeLimitPct != nil {
		return *row.ChargeLimitPct
	}
	return 0
}

func liveChargeFromRow(row *charges.Charge) *liveCharge {
	c := &liveCharge{
		id:         row.ID,
		startedAt:  row.StartedAt,
		startSoC:   row.StartSoCPct,
		lat:        row.Lat,
		lon:        row.Lon,
		maxPower:   row.MaxPowerKW,
		endAt:      row.EndedAt,
		endSoC:     row.EndSoCPct,
		finalState: row.FinalState,
		// Continue the energy and active-charging-time accumulators from
		// the persisted values so a mid-charge restart doesn't reset them.
		energyIntKWh:      row.EnergyAddedKWh,
		gapKWh:            row.GapKWh,
		progressKWh:       row.EnergyAddedKWh,
		activeSeconds:     row.ActiveSeconds,
		progressActiveSec: row.ActiveSeconds,
		limitPct:          limitFromRow(row),
		// Anchor the stale-session guard at the last advanced frame, not
		// zero. A zero lastMeaningfulAt makes the guard fall back to
		// startedAt and abandon any resumed charge older than the gap
		// window on the first idle frame after a restart.
		lastMeaningfulAt: row.EndedAt,
		lastProgressAt:   row.EndedAt,
		resumes:          1,
		baselineKWh:      row.EnergyAddedKWh,
		baselineAt:       row.EndedAt,
	}
	// The row's last frame anchors the integral, so the stretch between it and the first frame after the resume
	// (a restart, a handoff) is a gap like any other, credited from the SoC gained across it.
	if row.AvgPowerKW >= chargingPowerFloorKW && !row.EndedAt.IsZero() {
		c.lastPowerAt, c.lastPowerKW, c.lastPowerSoC = row.EndedAt, row.AvgPowerKW, row.EndSoCPct
	}
	return c
}

// sessionBaseEntry is one remembered session base: the session's start instant (RFC 3339, UTC) and the energy added to its total.
type sessionBaseEntry struct {
	Key  string  `json:"key"`
	Base float64 `json:"base"`
}

// maxSessionBases bounds the sessions remembered per charge.
const maxSessionBases = 4

// resumedEnergy is the energy of a resumed charge when Rivian's session total is available. The total counts per plug-in and
// restarts at a re-plug, so on its own it would replace what the stored row already holds. A session's base (what its total
// does not carry) is decided the first time the session is seen, from the energy the row holds at that moment, and remembered
// by the session's start instant, so any number of plug-ins chain and a session that reappears (the WS, REST and Parallax feeds
// can disagree about the current session while the live one lags a re-plug) reuses its base instead of being decided again:
//   - the session started after the row's last write (a new plug-in): all the held energy, held + total;
//   - it started before (the same plug-in: a restart or a handoff): only what the total does not explain, which is nothing
//     for a plain single-plug-in row and the earlier plug-ins' energy when a row already holds some, so a second restart
//     neither double counts nor drops the first part;
//   - the start is unknown: a total below the held energy is a reset and is added.
//
// The energy never goes down: it is at least what the row stored when it was resumed and at least what was last returned. One
// log line (no ids beyond the vehicle) notes a base.
func (m *StateMonitor) resumedEnergy(vehicleID string, c *liveCharge, sess *LiveSession) float64 {
	total := sess.TotalChargedEnergyKWh
	start, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(sess.StartTime))
	// The session's identity is its start instant, not its spelling: the feeds format the same time differently, and a changed
	// spelling must not look like a new plug-in (the held energy would be added twice).
	key := strings.TrimSpace(sess.StartTime)
	if err == nil {
		key = start.UTC().Format(time.RFC3339Nano)
	}
	base, known := 0.0, false
	for _, e := range c.sessionBases {
		if e.Key == key {
			base, known = e.Base, true
			break
		}
	}
	if !known {
		held := math.Max(c.lastResumed, c.baselineKWh)
		noise := math.Max(1, 0.05*held)
		switch {
		case err == nil && start.After(c.baselineAt):
			base = held
		case err == nil:
			if held-total > noise {
				base = held - total
			}
		case total < held-noise:
			base = held
		}
		c.sessionBases = append(c.sessionBases, sessionBaseEntry{Key: key, Base: base})
		if len(c.sessionBases) > maxSessionBases {
			c.sessionBases = c.sessionBases[len(c.sessionBases)-maxSessionBases:]
		}
		if base > 0 && m.logger != nil {
			m.logger.Info("resumed charge: the session total restarts at a plug-in, so the held energy is added",
				"vehicle", vehicleID, "held_kwh", held, "session_total_kwh", total, "added_kwh", base)
		}
	}
	e := math.Max(base+total, math.Max(c.lastResumed, c.baselineKWh))
	c.lastResumed = e
	return e
}

// closeStaleOpenCharges marks every live charge row for the vehicle
// OTHER than keepID whose final_state is still "charging_*" as
// abandoned. Retires orphans created by previous restarts so they
// don't show up as duplicate active sessions in the UI. Best-effort
// — failures are logged and swallowed.
func (m *StateMonitor) closeStaleOpenCharges(ctx context.Context, vehicleID, keepID string) {
	if m.chargesStore == nil {
		return
	}
	fctx, ok := m.fenceCtx(ctx, vehicleID, "charges")
	if !ok {
		return
	}
	cctx, cancel := context.WithTimeout(fctx, 1*time.Second)
	defer cancel()
	n, err := m.chargesStore.CloseStaleOpenLive(cctx, vehicleID, keepID)
	if errors.Is(err, fence.ErrFenced) {
		m.fenced("charges", vehicleID)
		return
	}
	if err != nil {
		m.noteWriteFailure("stale_charge", vehicleID, keepID, err)
		return
	}
	if n > 0 {
		m.logger.Info("closed stale open charges", "vehicle", vehicleID, "count", n, "kept", keepID)
	}
}

// minNonZero4 returns the smallest of the four arguments, ignoring
// zeros. Returns 0 only if all four are zero (sensor outage / sample
// taken before any TPMS reading has cycled). Used by the live
// recorder to compress the four tire-pressure corners into a single
// "worst tire" value persisted to vehicle_state.
func minNonZero4(a, b, c, d float64) float64 {
	min := 0.0
	for _, v := range [4]float64{a, b, c, d} {
		if v <= 0 {
			continue
		}
		if min == 0 || v < min {
			min = v
		}
	}
	return min
}

// readyUnreliable reports a vehicle whose charging_ready doesn't mean
// plugged in: an R2. R1s also report charging_ready while driving, but
// their charge open/close already relies on it, so the rule stays
// R2-only.
func (m *StateMonitor) readyUnreliable(vehicleID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v := m.vehicleInfo[vehicleID]
	return v != nil && strings.EqualFold(strings.TrimSpace(v.Model), "R2")
}

// observeFix counts a driving frame's location fix when it differs from the previous one. A frame with no position adds nothing.
func (d *liveDrive) observeFix(curr *State) {
	if curr.Latitude == 0 && curr.Longitude == 0 {
		return
	}
	key := fmt.Sprintf("p%.6f,%.6f", curr.Latitude, curr.Longitude)
	if !curr.LocationFixAt.IsZero() {
		key = "t" + strconv.FormatInt(curr.LocationFixAt.UnixNano(), 10)
	}
	if key != d.locKey {
		d.locKey = key
		d.locFixes++
	}
}

// locationUnavailableMinMi is how far a drive must go to say that its truck was not sharing its location during it.
const locationUnavailableMinMi = 0.5

// locationUnavailable: the drive moved (by the odometer) but its frames carried at most one distinct location fix and the path has at
// most one point, so there is no route to draw. The path condition keeps a drive that rehydrated on another pod from reading as
// unavailable just because the counters restarted.
func (d *liveDrive) locationUnavailable() bool {
	return driveDistanceMi(d) > locationUnavailableMinMi && d.locFixes <= 1 && len(d.path) <= 1
}

// DriveLocationObserver is optionally implemented by the SleepObserver (main's metrics adapter): told once for each closed drive that moved
// without the truck reporting where it was (rivolt_drives_location_unavailable_total, no labels).
type DriveLocationObserver interface {
	OnDriveLocationUnavailable()
}

// noteLocationUnavailable logs and counts, once per drive, a closed drive that moved without the truck reporting where it was. The log
// carries the last four characters of the vehicle id, the drive id and counts, never a place.
func (m *StateMonitor) noteLocationUnavailable(vehicleID string, d *liveDrive) {
	if d == nil || d.locNoted || !d.locationUnavailable() {
		return
	}
	d.locNoted = true
	if m.logger != nil {
		m.logger.Warn("vehicle not reporting location during drives",
			"vehicle", shortVehicle(vehicleID), "id", d.id, "distance_mi", math.Round(driveDistanceMi(d)*10)/10, "distinct_fixes", d.locFixes, "path_points", len(d.path))
	}
	m.mu.RLock()
	obs := m.sleepObserver
	m.mu.RUnlock()
	if o, ok := obs.(DriveLocationObserver); ok {
		o.OnDriveLocationUnavailable()
	}
}

// shapeValid reports whether every vertex of a route-fill shape is a real coordinate (the routing client checks the shape against its
// ends too; this is the recorder's own last line, so a fill can never put a point off the globe into a stored route).
func shapeValid(shape [][2]float64) bool {
	for _, p := range shape {
		if !validCoord(p[0], p[1]) {
			return false
		}
	}
	return true
}

// driveResumeMaxMilesPerMin bounds how far the odometer may have moved, per minute since the row was last written, for a driving frame to be
// the same trip: 90 mph. A truck that was parked and left again does not match (the odometer is where the row ended).
const driveResumeMaxMilesPerMin = 1.5

// resumeOpenDrive looks for the vehicle's live drive that the previous owner left open and continues it when this driving frame is plausibly the
// same trip: written within liveDriveMaxGap, the odometer moved no more than a truck could in that time (and did not go back), the row's
// vehicle and user are this monitor's. nil starts a new drive, as before. Any lookup problem is also nil: the worst case is the old behaviour.
func (m *StateMonitor) resumeOpenDrive(ctx context.Context, curr *State) *liveDrive {
	if m.drivesStore == nil || curr == nil {
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	row, err := m.drivesStore.LatestOpenLive(rctx, curr.VehicleID)
	if err != nil {
		m.logger.Debug("drive resume lookup failed", "vehicle", curr.VehicleID, "err", err.Error())
		return nil
	}
	if row == nil {
		return nil
	}
	gap := curr.At.Sub(row.EndedAt)
	if gap < -driveResumeClockSkew || gap > liveDriveMaxGap {
		m.logger.Info("not resuming an open drive row: its last write is outside the stale gap",
			"vehicle", curr.VehicleID, "id", row.ID, "gap", gap.Round(time.Second))
		return nil
	}
	if odoNow := curr.OdometerKm * kmToMi; odoNow > 0 && row.EndOdometerMi > 0 {
		moved := odoNow - row.EndOdometerMi
		if moved < -driveReopenMaxMi || moved > 0.5+driveResumeMaxMilesPerMin*gap.Minutes() {
			m.logger.Info("not resuming an open drive row: the odometer does not fit the same trip",
				"vehicle", curr.VehicleID, "id", row.ID, "moved_mi", moved)
			return nil
		}
	}
	d := liveDriveFromRow(row)
	m.logger.Info("resumed open drive from DB", "vehicle", curr.VehicleID, "id", row.ID,
		"started_at", row.StartedAt, "gap", gap.Round(time.Second).String(), "path_points", len(d.path))
	return d
}

// liveDriveFromRow rebuilds the in-memory drive from its stored row. The speed average continues from the stored value, weighted as one sample
// per minute of the drive (the row does not keep the sample count); the trailer reading and fix bookkeeping start fresh.
func liveDriveFromRow(row *drives.Drive) *liveDrive {
	n := int(row.EndedAt.Sub(row.StartedAt).Minutes())
	if n < 1 {
		n = 1
	}
	path := drives.DecodeRoute(row.RoutePolyline)
	var lastFix time.Time
	if len(path) > 0 {
		lastFix = row.EndedAt // the row's last write is its last frame: the start of the gap the first fix after the takeover may have to fill
	}
	return &liveDrive{
		resumedFromDB: true,
		lastFixAt:     lastFix,
		id:            row.ID,
		startedAt:     row.StartedAt,
		startSoC:      row.StartSoCPct,
		startOdoMi:    row.StartOdometerMi,
		startLat:      row.StartLat,
		startLon:      row.StartLon,
		maxSpeed:      row.MaxSpeedMph,
		sumSpeed:      row.AvgSpeedMph * float64(n),
		speedN:        n,
		endAt:         row.EndedAt,
		endSoC:        row.EndSoCPct,
		endOdoMi:      row.EndOdometerMi,
		endLat:        row.EndLat,
		endLon:        row.EndLon,
		path:          path,
	}
}

// seedGearOnly reports whether a driving gear on this frame is unconfirmed: this monitor reads drive dynamics from Parallax, the ownership is
// inside its takeover window, no Parallax gear frame has arrived since this pod acquired the vehicle, and the frame shows no motion or speed.
// Caller holds sessMu.
func (m *StateMonitor) seedGearOnly(curr *State, s *liveSessions) bool {
	if !m.parallaxDriveDynamics || s.takeover == nil || curr.motion || curr.SpeedKph > 0 {
		return false
	}
	if _, at := m.lastParallaxGear(curr.VehicleID); !at.IsZero() && !at.Before(s.takeover.at) {
		return false
	}
	s.takeover.held = true
	if !s.takeover.seedGearLogged {
		s.takeover.seedGearLogged = true
		m.logger.Info("takeover: driving gear from the REST seed alone, not opening a drive until a live gear frame or motion",
			"vehicle", shortVehicle(curr.VehicleID), "gear", curr.Gear)
	}
	return true
}
