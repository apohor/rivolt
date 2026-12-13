package rivian

import (
	"io"
	"log/slog"
	"testing"
	"time"
)

func stickyMonitor() *StateMonitor {
	m := NewStateMonitor(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.parallaxDriveDynamics = true
	return m
}

// An R2 reports gear and power on change only. A cache write that carries neither (a REST fold, a delta built without them) must not
// blank what a frame reported: a blank gear closed a drive mid-trip and the rest of it went unrecorded.
func TestCacheWriteKeepsReportedGearAndPower(t *testing.T) {
	m := stickyMonitor()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.putCacheLocked("v", &State{Gear: "D", PowerState: "go"})
	m.putCacheLocked("v", &State{OdometerKm: 5})
	if g := m.cache["v"]; g.Gear != "D" || g.PowerState != "go" {
		t.Fatalf("blank write dropped gear/power: %q %q", g.Gear, g.PowerState)
	}
	// A new gear or power is applied as before.
	m.putCacheLocked("v", &State{Gear: "P", PowerState: "go"})
	if g := m.cache["v"].Gear; g != "P" {
		t.Fatalf("new gear not applied: %q", g)
	}
	// Power leaving go releases the gear: nothing is driving.
	m.putCacheLocked("v", &State{Gear: "D", PowerState: "go"})
	m.putCacheLocked("v", &State{PowerState: "ready"})
	if g := m.cache["v"]; g.Gear != "" || g.PowerState != "ready" {
		t.Fatalf("gear kept after power left go: %q %q", g.Gear, g.PowerState)
	}
	// forgetVehicle (lease loss) still clears everything.
	m.mu.Unlock()
	m.forgetVehicle("v")
	m.mu.Lock()
	m.putCacheLocked("v", &State{})
	if g := m.cache["v"]; g.Gear != "" || g.PowerState != "" {
		t.Fatalf("state survived forgetVehicle: %q %q", g.Gear, g.PowerState)
	}
}

// A replay monitor's frames are full snapshots: a blank there is real.
func TestReplayMonitorCacheWriteTakesBlankGear(t *testing.T) {
	m := stickyMonitor()
	m.parallaxDriveDynamics = false
	m.mu.Lock()
	defer m.mu.Unlock()
	m.putCacheLocked("v", &State{Gear: "D", PowerState: "go", At: time.Now()})
	m.putCacheLocked("v", &State{})
	if g := m.cache["v"]; g.Gear != "" || g.PowerState != "" {
		t.Fatalf("replay write kept old values: %q %q", g.Gear, g.PowerState)
	}
}

// A hand-off seeds the new owner from REST, which has neither gear nor power for an R2: the old owner's recent snapshot fills them.
func TestSeedFoldsPeerGearAndPower(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	rest := &State{OdometerKm: 100}
	fresh := &State{Gear: "D", PowerState: "go", PowerStateAt: now.Add(-time.Minute), At: now.Add(-5 * time.Second)}
	got := foldPeerGearAndPower(rest, fresh, now)
	if got.Gear != "D" || got.PowerState != "go" || got.OdometerKm != 100 {
		t.Fatalf("fresh peer not folded: %+v", got)
	}
	if got := foldPeerGearAndPower(rest, &State{Gear: "D", PowerState: "go", At: now.Add(-10 * time.Minute)}, now); got.Gear != "" {
		t.Fatalf("old peer snapshot folded: %q", got.Gear)
	}
	if got := foldPeerGearAndPower(&State{Gear: "P", PowerState: "ready"}, fresh, now); got.Gear != "P" || got.PowerState != "ready" {
		t.Fatalf("a gear or power the seed already has must win: %q %q", got.Gear, got.PowerState)
	}
	if got := foldPeerGearAndPower(rest, nil, now); got != rest {
		t.Fatal("nil peer must return st")
	}
}

// Prime (a /api/state call on a quiet frame) replaces the live cache with a REST state, which has no gear or power for an R2. The drive
// in progress must stay one drive: closed by the fresh P, not by the blank.
func TestPrimeMidDriveKeepsTheDrive(t *testing.T) {
	r := gearlessRun("R2")
	r.run(t, []corpusEvent{
		{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60},
		evPx(10, rvmPowerState, pxPowerGo, 10),
		evPx(20, rvmDriveGear, pxD, 20),
		evVS(27, 30, 0),
		evVS(34, 30, kmToMi),
	})
	r.clock = r.at(36)
	cur := r.cached()
	r.m.Prime(replayVehicle, &State{VehicleID: replayVehicle, At: r.clock, OdometerKm: cur.OdometerKm, BatteryLevelPct: 60, SpeedKph: 0})
	if g := r.cached(); g.Gear != "D" || g.PowerState != "go" {
		t.Fatalf("Prime blanked the live state: gear %q power %q", g.Gear, g.PowerState)
	}
	r.run(t, []corpusEvent{
		evVS(41, 30, 2*kmToMi),
		evVS(48, 30, 3*kmToMi),
		evPx(55, rvmDriveGear, pxP, 55),
		evVS(62, 0, 3*kmToMi),
	})
	s := r.m.sessions[replayVehicle]
	if s.driveCounter != 1 || s.drive != nil {
		t.Fatalf("drives = %d, open = %v; want one drive, closed by the P", s.driveCounter, s.drive != nil)
	}
}
