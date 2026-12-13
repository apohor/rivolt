package rivian

import (
	"context"
	"strings"
	"sync/atomic"
	"time"
)

// What a deploy does to an open drive or charge is measured here, not guessed. When a pod takes a vehicle over (a roll, a crash, a
// rebalance) its recorder starts with no sessions and rehydrates them: from the Redis snapshot, for a charge also from its open DB row. If
// the vehicle is mid-session on the first frame and neither gave anything back, the recorder opens a NEW session and the trip or charge is
// split in two. Two events come out, through the observer main wires to the rivolt_session_* counters:
//
//	rehydrate: an open drive or charge was found at takeover, source snapshot or db;
//	rehydrate fresh + split: the vehicle was mid-session at takeover, nothing was found, and the previous row of that kind ended less than
//	                         splitGap before the new one began and no more than acquireSlack before the acquire (so it is the same trip or charge).
//
// A drive or charge that genuinely starts right after a takeover, with no previous row nearby or one that ended well before the hand-off, counts as nothing.
const (
	// takeoverWindow is how long after this pod acquired the vehicle's group a fresh session opening still counts as a takeover.
	takeoverWindow = 3 * time.Minute
	// splitGap is how close a previous row's end must be to the new session's start for it to count as a split of it.
	splitGap = 5 * time.Minute
	// acquireSlack: the previous row must also have ended no earlier than this before the acquire. A stop that ended well before the
	// hand-off (a coffee stop, then the roll) is a new drive, not a lost one.
	acquireSlack = 2 * time.Minute
	// ghostSettleDefault is how long classifyFresh waits before it reads the new row back: a drive that opened on a stale gear closes within
	// a second of the first live frame, and that is how a ghost shows itself.
	ghostSettleDefault = 15 * time.Second
	// ghostMaxDuration and ghostMaxMiles bound a ghost: a row that lasted no longer than this and moved no further.
	ghostMaxDuration = 5 * time.Second
	ghostMaxMiles    = 0.01
)

// Rollout events and sources, the label values of the counters.
const (
	RolloutRehydrate = "rehydrate"
	RolloutSplit     = "split"
	RolloutGhost     = "ghost"
	KindDrive        = "drive"
	KindCharge       = "charge"
	SourceSnapshot   = "snapshot"
	SourceDB         = "db"
	SourceFresh      = "fresh"
)

// takeoverTrack is what is left to decide about one ownership of a vehicle: it lives on the ownership's liveSessions.
type takeoverTrack struct {
	at                       time.Time // when this pod acquired the vehicle (EnsureSubscribed), else its first frame
	driveSrc, chargeSrc      string    // set at rehydrate when the snapshot held the session
	driveDecided, chargeDone bool
	driveRead, chargeRead    bool // the first frame that says what the vehicle is doing (a known gear / charger state) has been read
	driveIdleFirst           bool // it read parked: whatever drive opens later began after the hand-off
	chargeIdleFirst          bool // it read not charging: likewise for a charge
	seedGearLogged           bool // the seed-gear hold was logged once for this ownership
	held                     bool // the frame being processed was held by the seed-gear guard: it is no reading of what the vehicle is doing
}

// SetRolloutObserver wires the takeover counters: fn(event, kind, source) with event RolloutRehydrate (source snapshot, db or fresh) or
// RolloutSplit (source empty). Safe before Start.
func (m *StateMonitor) SetRolloutObserver(fn func(event, kind, source string)) { m.onRollout = fn }

func (m *StateMonitor) noteRollout(event, kind, source string) {
	if m.onRollout != nil {
		m.onRollout(event, kind, source)
	}
}

// acquiredAtOr is when this pod last began streaming the vehicle (EnsureSubscribed starts a subscription only on an acquire, so a vehicle
// that returns to this pod later in the same roll gets a new time), or now when it was never subscribed here (a frame pushed in a test).
func (m *StateMonitor) acquiredAtOr(vehicleID string) time.Time {
	m.mu.RLock()
	at, ok := m.acquiredAt[vehicleID]
	m.mu.RUnlock()
	if ok {
		return at
	}
	return m.clock()
}

// noteAcquired records the start of an ownership. Caller holds m.mu.
func (m *StateMonitor) noteAcquiredLocked(vehicleID string) {
	if m.acquiredAt == nil {
		m.acquiredAt = make(map[string]time.Time)
	}
	m.acquiredAt[vehicleID] = m.clock()
}

// beginTakeover starts tracking an ownership: called on the liveSessions that maybeRehydrate just returned, with a shared store wired.
func (m *StateMonitor) beginTakeover(vehicleID string, sess *liveSessions) {
	if sess == nil || m.liveStateStore == nil {
		return
	}
	t := &takeoverTrack{at: m.acquiredAtOr(vehicleID)}
	if sess.drive != nil {
		t.driveSrc = SourceSnapshot
	}
	if sess.charge != nil {
		t.chargeSrc = SourceSnapshot
	}
	sess.takeover = t
}

// noteTakeover runs after each lifecycle pass (caller holds sessMu) with the drive and charge as they were before it. At the first active
// pass of each kind in the takeover window it counts how the session came back, or hands a fresh opening to the split check.
func (m *StateMonitor) noteTakeover(vehicleID string, sess *liveSessions, curr *State, driveBefore *liveDrive, chargeBefore *liveCharge) {
	t := sess.takeover
	if t == nil {
		return
	}
	if m.clock().Sub(t.at) > takeoverWindow || (t.driveDecided && t.chargeDone) {
		sess.takeover = nil
		return
	}
	// A session cut by the hand-off is already running on the first frame that says what the vehicle is doing. A vehicle read as parked
	// (gear P) or not charging then, that starts one later, began a new drive or charge, however soon after the acquire: not a split. A
	// frame with no gear or charger state yet (a push merged into an empty State) reads as nothing and waits for the next one. A stale
	// seed replaying P mid-drive can still hide a split; that costs the metric only.
	held := t.held
	t.held = false
	if !t.driveRead && !held && (sess.drive != nil || strings.TrimSpace(curr.Gear) != "") {
		t.driveRead = true
		t.driveIdleFirst = sess.drive == nil && strings.EqualFold(strings.TrimSpace(curr.Gear), "P")
	}
	if !t.chargeRead && (sess.charge != nil || strings.TrimSpace(curr.ChargerState) != "") {
		t.chargeRead = true
		t.chargeIdleFirst = sess.charge == nil && !isChargingCS(curr.ChargerState)
	}
	if !t.driveDecided && sess.drive != nil {
		t.driveDecided = true
		switch {
		case t.driveSrc != "":
			m.noteRollout(RolloutRehydrate, KindDrive, t.driveSrc)
		case sess.drive != driveBefore && sess.drive.resumedFromDB:
			m.noteRollout(RolloutRehydrate, KindDrive, SourceDB) // G2a: the open drive row, no snapshot needed
		case sess.drive != driveBefore && !t.driveIdleFirst:
			go m.classifyFresh(vehicleID, KindDrive, sess.drive.id, sess.drive.startedAt, t.at, sess.drive.ghostFlag)
		}
	}
	if !t.chargeDone && sess.charge != nil {
		t.chargeDone = true
		switch {
		case t.chargeSrc != "":
			m.noteRollout(RolloutRehydrate, KindCharge, t.chargeSrc)
		case sess.charge != chargeBefore && sess.charge.resumes > 0:
			m.noteRollout(RolloutRehydrate, KindCharge, SourceDB)
		case sess.charge != chargeBefore && !t.chargeIdleFirst:
			go m.classifyFresh(vehicleID, KindCharge, sess.charge.id, sess.charge.startedAt, t.at, nil)
		}
	}
}

// classifyFresh counts a session opened at takeover with nothing to resume: a split when the previous row of that kind ended within splitGap
// of its start, else nothing (a genuinely new drive or charge). It reads the store, so it runs off the frame path.
func (m *StateMonitor) classifyFresh(vehicleID, kind, id string, startedAt, acquired time.Time, ghost *atomic.Bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	end, ok := m.previousSessionEnd(ctx, vehicleID, kind, id)
	if !ok || startedAt.Sub(end) > splitGap || end.Sub(startedAt) > splitGap || end.Before(acquired.Add(-acquireSlack)) {
		return
	}
	// A drive that opened on a stale gear and closed within seconds without moving is not the lost trip: count it as a ghost, not a split.
	if kind == KindDrive {
		if m.ghostSettle > 0 {
			time.Sleep(m.ghostSettle)
		}
		if ghost != nil && ghost.Load() {
			return // never stored, already counted as a ghost when it closed (noteGhostDrive)
		}
		gctx, gcancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer gcancel()
		if dur, miles, ok := m.ownDriveSpan(gctx, vehicleID, id); ok && dur <= ghostMaxDuration && miles < ghostMaxMiles {
			m.noteRollout(RolloutGhost, kind, GhostTakeover)
			return
		}
	}
	m.noteRollout(RolloutRehydrate, kind, SourceFresh)
	m.noteRollout(RolloutSplit, kind, "")
}

// ownDriveSpan is how long the stored row of the drive with this id lasted and how far it went, once it has closed.
func (m *StateMonitor) ownDriveSpan(ctx context.Context, vehicleID, id string) (time.Duration, float64, bool) {
	if m.ownSpan != nil {
		return m.ownSpan(ctx, vehicleID, id)
	}
	if m.drivesStore == nil {
		return 0, 0, false
	}
	dur, miles, ok, err := m.drivesStore.ClosedSpan(ctx, id)
	if err != nil {
		return 0, 0, false
	}
	return dur, miles, ok
}

// previousSessionEnd is the end of the newest stored row of kind for the vehicle other than the session with the given id.
func (m *StateMonitor) previousSessionEnd(ctx context.Context, vehicleID, kind, exclude string) (time.Time, bool) {
	if m.prevEnd != nil {
		return m.prevEnd(ctx, vehicleID, kind, exclude)
	}
	switch kind {
	case KindDrive:
		if m.drivesStore == nil {
			return time.Time{}, false
		}
		rows, err := m.drivesStore.ListRecentForVehicle(ctx, vehicleID, 3, false)
		if err != nil {
			return time.Time{}, false
		}
		for _, r := range rows {
			if r.ID != exclude {
				return r.EndedAt, true
			}
		}
	case KindCharge:
		if m.chargesStore == nil {
			return time.Time{}, false
		}
		rows, err := m.chargesStore.ListRecentForVehicle(ctx, vehicleID, 3)
		if err != nil {
			return time.Time{}, false
		}
		for _, r := range rows {
			if r.ID != exclude {
				return r.EndedAt, true
			}
		}
	}
	return time.Time{}, false
}
