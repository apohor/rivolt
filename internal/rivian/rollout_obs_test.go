package rivian

import (
	"context"
	"sync"
	"testing"
	"time"
)

// rolloutEvents collects what a monitor's rollout observer is told.
type rolloutEvents struct {
	mu  sync.Mutex
	got []string
}

func (r *rolloutEvents) observe(event, kind, source string) {
	r.mu.Lock()
	r.got = append(r.got, event+"/"+kind+"/"+source)
	r.mu.Unlock()
}

func (r *rolloutEvents) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.got...)
}

// waitFor polls for n events (the split check runs off the frame path).
func (r *rolloutEvents) waitFor(t *testing.T, n int) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if g := r.list(); len(g) >= n {
			return g
		}
		time.Sleep(5 * time.Millisecond)
	}
	return r.list()
}

const rolloutVID = "veh-roll"

var rolloutAt = time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)

// rolloutMonitor is a pod's monitor on a clock pinned to the frames' time: the pod acquired the vehicle at minute 5 of the test timeline.
func rolloutMonitor(store LiveStateStore, ev *rolloutEvents, prevEnd func() (time.Time, bool)) *StateMonitor {
	m := NewStateMonitor(nil, nil)
	m.now = func() time.Time { return rolloutAt.Add(5 * time.Minute) }
	m.noteAcquiredLocked(rolloutVID)
	m.ghostSettle = 0
	m.SetLiveStateStore(store)
	m.vehicleInfo[rolloutVID] = &Vehicle{ID: rolloutVID, Model: "R1T"}
	m.SetRolloutObserver(ev.observe)
	if prevEnd != nil {
		m.prevEnd = func(context.Context, string, string, string) (time.Time, bool) { return prevEnd() }
	}
	return m
}

func driveFrame(minute int) *State {
	return &State{VehicleID: rolloutVID, At: rolloutAt.Add(time.Duration(minute) * time.Minute), Gear: "D", SpeedKph: 80,
		BatteryLevelPct: 70 - float64(minute)/10, OdometerKm: 30000 + float64(minute), Latitude: 32.7, Longitude: -96.8}
}

func chargeFrame(minute int) *State {
	return &State{VehicleID: rolloutVID, At: rolloutAt.Add(time.Duration(minute) * time.Minute), Gear: "P", ChargerState: "charging_active",
		ChargerStatus: "chrgr_sts_connected_charging", ChargerPowerKW: 7.5, BatteryLevelPct: 20 + float64(minute)/10, OdometerKm: 30000}
}

// A drive that comes back from the Redis snapshot is counted as a snapshot rehydrate and nothing else.
func TestRolloutDriveFromSnapshot(t *testing.T) {
	ctx := context.Background()
	store := newMemLiveStateStore()
	owner := rolloutMonitor(store, &rolloutEvents{}, nil)
	for i := 0; i < 5; i++ {
		owner.applyVehicleStatePush(ctx, rolloutVID, driveFrame(i))
	}
	ev := &rolloutEvents{}
	peer := rolloutMonitor(store, ev, nil)
	peer.applyVehicleStatePush(ctx, rolloutVID, driveFrame(6))
	peer.applyVehicleStatePush(ctx, rolloutVID, driveFrame(7))
	if got := ev.waitFor(t, 1); len(got) != 1 || got[0] != "rehydrate/drive/snapshot" {
		t.Fatalf("events %v, want one rehydrate/drive/snapshot", got)
	}
}

// With no snapshot and a previous drive that ended two minutes before, the new drive is a split of it.
func TestRolloutDriveLostIsASplit(t *testing.T) {
	ctx := context.Background()
	ev := &rolloutEvents{}
	m := rolloutMonitor(newMemLiveStateStore(), ev, func() (time.Time, bool) { return rolloutAt.Add(4 * time.Minute), true })
	m.applyVehicleStatePush(ctx, rolloutVID, driveFrame(6))
	m.applyVehicleStatePush(ctx, rolloutVID, driveFrame(7))
	got := ev.waitFor(t, 2)
	if len(got) != 2 || got[0] != "rehydrate/drive/fresh" || got[1] != "split/drive/" {
		t.Fatalf("events %v, want rehydrate/drive/fresh then split/drive/", got)
	}
}

// A drive that begins at takeover with no previous drive nearby is just a new drive: nothing is counted.
func TestRolloutNewDriveIsNotASplit(t *testing.T) {
	ctx := context.Background()
	for name, prev := range map[string]func() (time.Time, bool){
		"previous drive an hour old": func() (time.Time, bool) { return rolloutAt.Add(-time.Hour), true },
		"no previous drive":          func() (time.Time, bool) { return time.Time{}, false },
	} {
		ev := &rolloutEvents{}
		m := rolloutMonitor(newMemLiveStateStore(), ev, prev)
		m.applyVehicleStatePush(ctx, rolloutVID, driveFrame(6))
		time.Sleep(100 * time.Millisecond)
		if got := ev.list(); len(got) != 0 {
			t.Errorf("%s: events %v, want none", name, got)
		}
	}
}

// A charge comes back from the snapshot, or is split when neither the snapshot nor the DB had it.
func TestRolloutCharge(t *testing.T) {
	ctx := context.Background()
	store := newMemLiveStateStore()
	owner := rolloutMonitor(store, &rolloutEvents{}, nil)
	for i := 0; i < 5; i++ {
		owner.applyVehicleStatePush(ctx, rolloutVID, chargeFrame(i))
	}
	ev := &rolloutEvents{}
	peer := rolloutMonitor(store, ev, nil)
	peer.applyVehicleStatePush(ctx, rolloutVID, chargeFrame(6))
	if got := ev.waitFor(t, 1); len(got) != 1 || got[0] != "rehydrate/charge/snapshot" {
		t.Fatalf("snapshot: events %v", got)
	}

	ev2 := &rolloutEvents{}
	lost := rolloutMonitor(newMemLiveStateStore(), ev2, func() (time.Time, bool) { return rolloutAt.Add(3 * time.Minute), true })
	lost.applyVehicleStatePush(ctx, rolloutVID, chargeFrame(6))
	if got := ev2.waitFor(t, 2); len(got) != 2 || got[1] != "split/charge/" {
		t.Fatalf("lost: events %v", got)
	}
}

// Each kind is decided once per ownership: later frames of the same drive add nothing.
func TestRolloutCountsOncePerOwnership(t *testing.T) {
	ctx := context.Background()
	store := newMemLiveStateStore()
	owner := rolloutMonitor(store, &rolloutEvents{}, nil)
	owner.applyVehicleStatePush(ctx, rolloutVID, driveFrame(0))
	ev := &rolloutEvents{}
	peer := rolloutMonitor(store, ev, nil)
	for i := 1; i < 10; i++ {
		peer.applyVehicleStatePush(ctx, rolloutVID, driveFrame(i))
	}
	time.Sleep(100 * time.Millisecond)
	if got := ev.list(); len(got) != 1 {
		t.Fatalf("events %v, want exactly one", got)
	}
}

// A vehicle that comes back to a pod that held it earlier in the same roll (A to B to A) is a new ownership with a new acquire time, and a
// drive lost on the way back is a split too.
func TestRolloutVehicleReturnsToTheSamePod(t *testing.T) {
	ctx := context.Background()
	ev := &rolloutEvents{}
	now := rolloutAt
	m := rolloutMonitor(newMemLiveStateStore(), ev, func() (time.Time, bool) { return rolloutAt.Add(14 * time.Minute), true })
	m.now = func() time.Time { return now }
	m.mu.Lock()
	m.acquiredAt[rolloutVID] = rolloutAt // first stay on this pod
	m.mu.Unlock()
	m.applyVehicleStatePush(ctx, rolloutVID, driveFrame(1))
	m.forgetVehicle(rolloutVID)                 // it moved to the peer
	m.SetLiveStateStore(newMemLiveStateStore()) // and the snapshot is gone when it comes back
	// Back at minute 15: a new acquire, no snapshot (Redis lost it), the previous drive ended at minute 14.
	now = rolloutAt.Add(15 * time.Minute)
	m.mu.Lock()
	m.noteAcquiredLocked(rolloutVID)
	m.mu.Unlock()
	m.applyVehicleStatePush(ctx, rolloutVID, driveFrame(16))
	if got := ev.waitFor(t, 2); len(got) != 2 || got[1] != "split/drive/" {
		t.Fatalf("events %v, want a fresh rehydrate and a split on the second ownership", got)
	}
}

// A real new drive that starts after a stop that ended well before the hand-off is not a split, even inside the 5 minute gap.
func TestRolloutStopEndedLongBeforeTheAcquireIsANewDrive(t *testing.T) {
	ctx := context.Background()
	ev := &rolloutEvents{}
	// Acquire at minute 5; the previous drive ended at minute 1 (4 minutes before the acquire); the new one starts at minute 6.
	m := rolloutMonitor(newMemLiveStateStore(), ev, func() (time.Time, bool) { return rolloutAt.Add(1 * time.Minute), true })
	m.applyVehicleStatePush(ctx, rolloutVID, driveFrame(6))
	time.Sleep(100 * time.Millisecond)
	if got := ev.list(); len(got) != 0 {
		t.Fatalf("events %v, want none: the stop ended before the hand-off", got)
	}
}

// The Nov 27 false alarm: a rebalance hands the vehicle over just as the drive ends (the old pod closed the row at the acquire), the truck
// is parked on the new pod's first frame and drives again two minutes later. A previous row ending at the acquire and a drive inside the
// takeover window look like a split, but the truck was parked on the first frame, so this is a new drive.
func TestRolloutShortStopAfterTheHandOffIsNotASplit(t *testing.T) {
	ctx := context.Background()
	ev := &rolloutEvents{}
	m := rolloutMonitor(newMemLiveStateStore(), ev, func() (time.Time, bool) { return rolloutAt.Add(5 * time.Minute), true })
	m.applyVehicleStatePush(ctx, rolloutVID, &State{VehicleID: rolloutVID, At: rolloutAt.Add(5*time.Minute + 5*time.Second), Gear: "P", OdometerKm: 30000})
	m.applyVehicleStatePush(ctx, rolloutVID, driveFrame(7))
	m.applyVehicleStatePush(ctx, rolloutVID, driveFrame(8))
	time.Sleep(100 * time.Millisecond)
	if got := ev.list(); len(got) != 0 {
		t.Fatalf("events %v, want none: the truck was parked when the pod took it over", got)
	}
}

// A push merged into an empty State (the seed failed) has no gear yet: that is no reading, so a drive cut by the hand-off that shows up on
// the next frame still counts as a split.
func TestRolloutFirstFrameWithoutGearIsNoReading(t *testing.T) {
	ctx := context.Background()
	ev := &rolloutEvents{}
	m := rolloutMonitor(newMemLiveStateStore(), ev, func() (time.Time, bool) { return rolloutAt.Add(5 * time.Minute), true })
	m.applyVehicleStatePush(ctx, rolloutVID, &State{VehicleID: rolloutVID, At: rolloutAt.Add(5*time.Minute + 5*time.Second), OdometerKm: 30000})
	m.applyVehicleStatePush(ctx, rolloutVID, driveFrame(6))
	m.applyVehicleStatePush(ctx, rolloutVID, driveFrame(7))
	if got := ev.waitFor(t, 2); len(got) != 2 || got[1] != "split/drive/" {
		t.Fatalf("events %v, want a fresh rehydrate and a split", got)
	}
}

// A drive continued from its database row at takeover (RIVOLT_DRIVE_DB_RESUME) counts as a db rehydrate, not as a fresh drive that could be a split.
func TestRolloutDriveResumedFromTheDatabase(t *testing.T) {
	ev := &rolloutEvents{}
	m := rolloutMonitor(newMemLiveStateStore(), ev, func() (time.Time, bool) { return rolloutAt.Add(4 * time.Minute), true })
	sess := &liveSessions{takeover: &takeoverTrack{at: rolloutAt.Add(5 * time.Minute)}}
	sess.drive = &liveDrive{id: "d1", startedAt: rolloutAt, resumedFromDB: true}
	m.noteTakeover(rolloutVID, sess, &State{VehicleID: rolloutVID}, nil, nil)
	if got := ev.waitFor(t, 1); len(got) != 1 || got[0] != "rehydrate/drive/db" {
		t.Fatalf("events %v, want one rehydrate/drive/db and no split", got)
	}
	time.Sleep(50 * time.Millisecond)
	if got := ev.list(); len(got) != 1 {
		t.Errorf("more events after the db rehydrate: %v", got)
	}
}

// seedGearFrame is the first frame after a takeover on a Parallax truck: the REST seed's stale gear D, a stopped truck.
func seedGearFrame(minute int) *State {
	f := driveFrame(minute)
	f.SpeedKph = 0
	return f
}

func rolloutOpenDrive(m *StateMonitor) *liveDrive {
	m.sessMu.Lock()
	defer m.sessMu.Unlock()
	if s := m.sessions[rolloutVID]; s != nil {
		return s.drive
	}
	return nil
}

// The 20:27:53 shape: the seed carries gear D for a truck that parked a moment ago and the first live Parallax frame says P. No drive opens.
func TestTakeoverSeedGearAloneOpensNoDrive(t *testing.T) {
	ctx := context.Background()
	ev := &rolloutEvents{}
	m := rolloutMonitor(newMemLiveStateStore(), ev, func() (time.Time, bool) { return rolloutAt.Add(4 * time.Minute), true })
	m.parallaxDriveDynamics = true
	m.applyVehicleStatePush(ctx, rolloutVID, seedGearFrame(6))
	if rolloutOpenDrive(m) != nil {
		t.Fatal("a drive opened on the seed's gear alone")
	}
	park := seedGearFrame(6)
	park.Gear = "P"
	m.applyVehicleStatePush(ctx, rolloutVID, park)
	if rolloutOpenDrive(m) != nil {
		t.Fatal("a drive is open after the live frame said P")
	}
	time.Sleep(50 * time.Millisecond)
	if got := ev.list(); len(got) != 0 {
		t.Fatalf("events %v, want none", got)
	}
}

// A live Parallax driving gear frame, or motion, confirms the seed's gear: the drive opens.
func TestTakeoverSeedGearConfirmedOpensTheDrive(t *testing.T) {
	ctx := context.Background()
	m := rolloutMonitor(newMemLiveStateStore(), &rolloutEvents{}, nil)
	m.parallaxDriveDynamics = true
	m.applyVehicleStatePush(ctx, rolloutVID, seedGearFrame(6))
	if rolloutOpenDrive(m) != nil {
		t.Fatal("a drive opened on the seed's gear alone")
	}
	m.mu.Lock()
	m.lastPxGear[rolloutVID], m.lastPxGearAt[rolloutVID] = "D", m.clock()
	m.mu.Unlock()
	m.applyVehicleStatePush(ctx, rolloutVID, seedGearFrame(6))
	if rolloutOpenDrive(m) == nil {
		t.Fatal("no drive after a live Parallax D")
	}

	moving := rolloutMonitor(newMemLiveStateStore(), &rolloutEvents{}, nil)
	moving.parallaxDriveDynamics = true
	moving.applyVehicleStatePush(ctx, rolloutVID, driveFrame(6))
	if rolloutOpenDrive(moving) == nil {
		t.Fatal("no drive on a moving truck")
	}
}

// A Parallax gear frame from before this pod acquired the vehicle confirms nothing.
func TestTakeoverSeedGearOlderParallaxFrameDoesNotConfirm(t *testing.T) {
	ctx := context.Background()
	m := rolloutMonitor(newMemLiveStateStore(), &rolloutEvents{}, nil)
	m.parallaxDriveDynamics = true
	m.mu.Lock()
	m.lastPxGear[rolloutVID], m.lastPxGearAt[rolloutVID] = "D", m.clock().Add(-time.Minute)
	m.mu.Unlock()
	m.applyVehicleStatePush(ctx, rolloutVID, seedGearFrame(6))
	if rolloutOpenDrive(m) != nil {
		t.Fatal("a stale Parallax frame confirmed the seed's gear")
	}
}

// A takeover drive that closed within seconds without moving is counted as a ghost, not a split.
func TestRolloutGhostIsNotASplit(t *testing.T) {
	ctx := context.Background()
	ev := &rolloutEvents{}
	m := rolloutMonitor(newMemLiveStateStore(), ev, func() (time.Time, bool) { return rolloutAt.Add(4 * time.Minute), true })
	m.ownSpan = func(context.Context, string, string) (time.Duration, float64, bool) {
		return 360 * time.Millisecond, 0, true
	}
	m.applyVehicleStatePush(ctx, rolloutVID, driveFrame(6))
	ev.waitFor(t, 1)
	time.Sleep(50 * time.Millisecond)
	got := ev.list()
	if len(got) != 1 || got[0] != "ghost/drive/takeover" {
		t.Fatalf("events %v, want only ghost/drive/takeover", got)
	}
}

// A takeover drive that lasted and moved is still a split.
func TestRolloutRealDriveStaysASplit(t *testing.T) {
	ctx := context.Background()
	ev := &rolloutEvents{}
	m := rolloutMonitor(newMemLiveStateStore(), ev, func() (time.Time, bool) { return rolloutAt.Add(4 * time.Minute), true })
	m.ownSpan = func(context.Context, string, string) (time.Duration, float64, bool) {
		return 3 * time.Minute, 1.2, true
	}
	m.applyVehicleStatePush(ctx, rolloutVID, driveFrame(6))
	got := ev.waitFor(t, 2)
	if len(got) != 2 || got[1] != "split/drive/" {
		t.Fatalf("events %v, want rehydrate/drive/fresh then split/drive/", got)
	}
}

// The first read of the takeover is a live frame, not the held seed frame: seed D, live P, then a real drive a minute later is no split.
func TestTakeoverHeldSeedFrameIsNoFirstRead(t *testing.T) {
	ctx := context.Background()
	ev := &rolloutEvents{}
	m := rolloutMonitor(newMemLiveStateStore(), ev, func() (time.Time, bool) { return rolloutAt.Add(4 * time.Minute), true })
	m.parallaxDriveDynamics = true
	m.applyVehicleStatePush(ctx, rolloutVID, seedGearFrame(6))
	park := seedGearFrame(6)
	park.Gear = "P"
	m.applyVehicleStatePush(ctx, rolloutVID, park)
	m.mu.Lock()
	m.lastPxGear[rolloutVID], m.lastPxGearAt[rolloutVID] = "D", m.clock()
	m.mu.Unlock()
	m.applyVehicleStatePush(ctx, rolloutVID, driveFrame(7))
	if rolloutOpenDrive(m) == nil {
		t.Fatal("the new drive did not open")
	}
	time.Sleep(100 * time.Millisecond)
	if got := ev.list(); len(got) != 0 {
		t.Fatalf("events %v, want none: a drive that began after the parked read is not a split", got)
	}
}
