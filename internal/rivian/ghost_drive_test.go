package rivian

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/apohor/rivolt/internal/charges"
	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/drives"
)

// ghostRig is a monitor whose drive and charge stores point at a dead database: every row that reaches a store is a counted write
// failure, so "nothing persisted" reads as zero failures per kind.
type ghostRig struct {
	m      *StateMonitor
	ev     *rolloutEvents
	mu     sync.Mutex
	writes map[string]int
}

func newGhostRig(t *testing.T) *ghostRig {
	t.Helper()
	r := &ghostRig{ev: &rolloutEvents{}, writes: map[string]int{}}
	RecorderWriteFailureObserver = func(kind string) { r.mu.Lock(); r.writes[kind]++; r.mu.Unlock() }
	t.Cleanup(func() { RecorderWriteFailureObserver = nil })
	dead, err := sql.Open("pgx", "postgres://nobody:x@127.0.0.1:1/none?connect_timeout=1&sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dead.Close() })
	uid := uuid.New()
	ds, err := drives.OpenStore(dead, uid, db.NewVehicleResolverFactory(dead).For(uid))
	if err != nil {
		t.Fatal(err)
	}
	cs, err := charges.OpenStore(dead, uid, db.NewVehicleResolverFactory(dead).For(uid))
	if err != nil {
		t.Fatal(err)
	}
	r.m = rolloutMonitor(newMemLiveStateStore(), r.ev, nil)
	r.m.SetStores(nil, ds, cs)
	// Half an hour after the pod acquired the vehicle: out of the takeover window unless a test asks for it.
	r.m.now = func() time.Time { return rolloutAt.Add(35 * time.Minute) }
	return r
}

func (r *ghostRig) count(kind string) int { r.mu.Lock(); defer r.mu.Unlock(); return r.writes[kind] }

// ghostFrame is one frame of a truck standing still at the odometer in gear g, sec seconds into the timeline (minute 0 is rolloutAt).
func ghostFrame(sec int, gear string, speedKph, odoKm float64) *State {
	return &State{VehicleID: rolloutVID, At: rolloutAt.Add(time.Duration(sec) * time.Second), Gear: gear, SpeedKph: speedKph,
		BatteryLevelPct: 70, OdometerKm: odoKm, Latitude: 32.7, Longitude: -96.8}
}

func (r *ghostRig) push(fr ...*State) {
	for _, f := range fr {
		r.m.applyVehicleStatePush(context.Background(), rolloutVID, f)
	}
}

func ghostEvents(ev *rolloutEvents) []string {
	var out []string
	for _, e := range ev.list() {
		if len(e) >= 5 && e[:5] == "ghost" {
			out = append(out, e)
		}
	}
	return out
}

// The Dec 12 shape: P, then D for a second or two with nothing moving, then P. No drive reaches the store; one shift_no_motion ghost is counted.
func TestGhostShiftNoMotionIsNotPersisted(t *testing.T) {
	r := newGhostRig(t)
	r.push(ghostFrame(0, "P", 0, 30000), ghostFrame(3, "D", 0, 30000), ghostFrame(4, "D", 0, 30000), ghostFrame(5, "P", 0, 30000))
	if n := r.count("drive_upsert"); n != 0 {
		t.Fatalf("%d drive writes attempted for a shift that moved nothing, want 0", n)
	}
	if got := ghostEvents(r.ev); len(got) != 1 || got[0] != "ghost/drive/shift_no_motion" {
		t.Fatalf("events %v, want one ghost/drive/shift_no_motion", got)
	}
}

// A real short drive still records: speed shows within seconds, the row is written, and nothing is counted as a ghost.
func TestGhostShortRealDriveStillRecords(t *testing.T) {
	r := newGhostRig(t)
	r.push(ghostFrame(0, "P", 0, 30000), ghostFrame(3, "D", 0, 30000), ghostFrame(5, "D", 12, 30000.01),
		ghostFrame(9, "D", 15, 30000.05), ghostFrame(12, "P", 0, 30000.08), ghostFrame(24, "P", 0, 30000.08))
	if n := r.count("drive_upsert"); n == 0 {
		t.Fatal("a drive that moved was not written")
	}
	if got := ghostEvents(r.ev); len(got) != 0 {
		t.Fatalf("a real drive was counted as a ghost: %v", got)
	}
}

// Speed alone is motion, even when the odometer has not ticked yet; and a truck that sits in gear past the bound is written as before.
func TestGhostBoundsSpeedAndDuration(t *testing.T) {
	r := newGhostRig(t)
	r.push(ghostFrame(0, "P", 0, 30000), ghostFrame(2, "D", 0, 30000), ghostFrame(4, "D", 20, 30000), ghostFrame(6, "P", 0, 30000), ghostFrame(18, "P", 0, 30000))
	if r.count("drive_upsert") == 0 || len(ghostEvents(r.ev)) != 0 {
		t.Fatalf("speed on a frame did not make it a drive: writes=%d events=%v", r.count("drive_upsert"), ghostEvents(r.ev))
	}
	r2 := newGhostRig(t)
	r2.push(ghostFrame(0, "P", 0, 30000), ghostFrame(2, "D", 0, 30000), ghostFrame(9, "D", 0, 30000), ghostFrame(10, "P", 0, 30000))
	if r2.count("drive_upsert") == 0 || len(ghostEvents(r2.ev)) != 0 {
		t.Fatalf("a drive that sat in gear past ghostMaxDuration was not written: writes=%d", r2.count("drive_upsert"))
	}
}

// The gear shows up after a long silence (the vehicleState stream had stalled): counted as stall_gap.
func TestGhostAfterStallGapIsLabelled(t *testing.T) {
	r := newGhostRig(t)
	r.push(ghostFrame(0, "P", 0, 30000), ghostFrame(90, "D", 0, 30000), ghostFrame(91, "P", 0, 30000))
	if n := r.count("drive_upsert"); n != 0 {
		t.Fatalf("%d drive writes, want 0", n)
	}
	if got := ghostEvents(r.ev); len(got) != 1 || got[0] != "ghost/drive/stall_gap" {
		t.Fatalf("events %v, want one ghost/drive/stall_gap", got)
	}
}

// A takeover whose first frame carries a stale gear: counted once as takeover, never stored, and the split check does not count it again
// or as a split of the trip the old pod closed.
func TestGhostAtTakeoverIsCountedOnceNotASplit(t *testing.T) {
	r := newGhostRig(t)
	r.m.prevEnd = func(context.Context, string, string, string) (time.Time, bool) {
		return rolloutAt.Add(4 * time.Minute), true
	}
	r.m.ghostSettle = 300 * time.Millisecond
	r.m.now = func() time.Time { return rolloutAt.Add(5 * time.Minute) }
	r.push(seedGearFrame(6), ghostFrame(6*60+1, "P", 0, 30006))
	time.Sleep(600 * time.Millisecond)
	if n := r.count("drive_upsert"); n != 0 {
		t.Fatalf("%d drive writes, want 0", n)
	}
	got := r.ev.list()
	if len(got) != 1 || got[0] != "ghost/drive/takeover" {
		t.Fatalf("events %v, want exactly ghost/drive/takeover (no split, no second ghost)", got)
	}
}

// A shift while plugged in, after the charge has finished, leaves the finished charge alone: no further charge write, no drive row.
func TestGhostShiftWhilePluggedInLeavesTheChargeAlone(t *testing.T) {
	r := newGhostRig(t)
	r.push(chargeFrame(0), chargeFrame(1))
	done := ghostFrame(130, "P", 0, 30000)
	done.ChargerState, done.ChargerStatus = "charging_complete", "chrgr_sts_connected_no_chrg"
	r.push(done)
	chargeWrites := r.count("charge_upsert")
	if chargeWrites == 0 {
		t.Fatal("the charge was never written: the test proves nothing")
	}
	plugged := func(sec int, gear string) *State {
		f := ghostFrame(sec, gear, 0, 30000)
		f.ChargerState, f.ChargerStatus = "charging_complete", "chrgr_sts_connected_no_chrg"
		return f
	}
	r.push(plugged(200, "D"), plugged(201, "D"), plugged(202, "P"))
	if n := r.count("drive_upsert"); n != 0 {
		t.Fatalf("%d drive writes for a shift while plugged in, want 0", n)
	}
	if got := ghostEvents(r.ev); len(got) != 1 {
		t.Fatalf("ghost events %v, want exactly one for the shift", got)
	}
	if n := r.count("charge_upsert"); n != chargeWrites {
		t.Fatalf("charge writes went from %d to %d across a gear shift", chargeWrites, n)
	}
}

// A drive handed over in its first seconds keeps what it knew: that it showed speed, and why it would be a ghost.
func TestGhostFieldsSurviveTheSnapshot(t *testing.T) {
	s := &liveSessions{drive: &liveDrive{id: "d1", startedAt: rolloutAt, endAt: rolloutAt.Add(2 * time.Second), moved: true,
		ghostReason: GhostStallGap, ghostCount: true}}
	back := liveSessionsFromSnapshot(s.snapshot())
	if d := back.drive; d == nil || !d.moved || d.ghostReason != GhostStallGap || !d.ghostCount || d.ghostFlag == nil {
		t.Fatalf("restored drive %+v lost its ghost state", d)
	}
	if back.drive.noMotionGhost() {
		t.Fatal("a drive that showed speed restored as a ghost")
	}
}
