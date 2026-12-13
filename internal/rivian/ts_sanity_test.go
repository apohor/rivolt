package rivian

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestBadFrameTime(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		ts   int64
		bad  bool
	}{
		{"unknown", 0, false},
		{"now ms", now.UnixMilli(), false},
		{"replay from days ago", now.Add(-5 * 24 * time.Hour).UnixMilli(), false},
		{"unix seconds read as ms", now.Unix(), true},
		{"gps seconds read as ms", now.Unix() - gpsToUnixSeconds, true},
		{"ms read as seconds", now.UnixMilli() * 1000, true},
		{"two days ahead", now.Add(48 * time.Hour).UnixMilli(), true},
		{"an hour ahead", now.Add(time.Hour).UnixMilli(), false},
	} {
		if got := badFrameTime(tc.ts, now); got != tc.bad {
			t.Errorf("%s: bad = %v, want %v", tc.name, got, tc.bad)
		}
	}
}

type badTsCount struct {
	mu sync.Mutex
	n  map[string]int
}

func watchBadTs(t *testing.T) *badTsCount {
	c := &badTsCount{n: map[string]int{}}
	SetBadTimestampObserver(func(topic, model string) { c.mu.Lock(); c.n[topic+"|"+model]++; c.mu.Unlock() })
	t.Cleanup(func() { SetBadTimestampObserver(nil) })
	return c
}
func (c *badTsCount) get(k string) int { c.mu.Lock(); defer c.mu.Unlock(); return c.n[k] }

// Per topic: the times an R2 sends on gear, power state and odometer are epoch milliseconds and apply; the same frame stamped in
// seconds is an implausible time, is counted, and is not used. Only gnss is in seconds, and it is read as such without a count.
func TestFrameTimeUnitsPerTopic(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		rvm   string
		enum  uint64
		check func(*State) bool
	}{
		{rvmDriveGear, pxD, func(s *State) bool { return s.Gear == "D" }},
		{rvmPowerState, pxPowerGo, func(s *State) bool { return s.PowerState == "go" }},
	} {
		for _, unit := range []string{"unix_ms", "unix_s"} {
			c := watchBadTs(t)
			r := gearlessRun("R2")
			now := time.Now()
			r.clock = now
			r.m.now = func() time.Time { return now }
			r.m.applyVehicleStatePush(ctx, replayVehicle, &State{VehicleID: replayVehicle, At: now, BatteryLevelPct: 60, OdometerKm: 100})
			ts := gnssRawTime(unit, now)
			r.m.onDriveDynamicsFrame(ctx, replayVehicle, DriveDynamicsFrame{RVM: tc.rvm, Value: tc.enum, ValueOK: true, Payload: pbVarints(1, tc.enum), TimestampMs: ts})
			applied, counted := tc.check(r.cached()), c.get(tc.rvm+"|r2")
			if unit == "unix_ms" && (!applied || counted != 0) {
				t.Errorf("%s in ms: applied=%v counted=%d, want applied and not counted", tc.rvm, applied, counted)
			}
			if unit == "unix_s" && (applied || counted != 1) {
				t.Errorf("%s in seconds: applied=%v counted=%d, want ignored and counted once", tc.rvm, applied, counted)
			}
		}
	}
	// gnss in seconds (R2) and in ms (R1): read, not counted; garbage: counted.
	for _, tc := range []struct {
		unit string
		bad  bool
	}{{"unix_ms", false}, {"unix_s", false}, {"gps_s", false}} {
		c := watchBadTs(t)
		r := gearlessRun("R2")
		r.m.applyVehicleStatePush(ctx, replayVehicle, &State{VehicleID: replayVehicle, At: r.clock, BatteryLevelPct: 60, OdometerKm: 100})
		r.m.applyDynamicsGNSS(ctx, replayVehicle, &DynamicsGNSS{Latitude: 1, Longitude: 1, TimestampMs: gnssRawTime(tc.unit, r.clock)})
		if got := c.get("dynamics.vehicle.gnss|r2") != 0; got != tc.bad {
			t.Errorf("gnss %s counted = %v, want %v", tc.unit, got, tc.bad)
		}
	}
	c := watchBadTs(t)
	r := gearlessRun("R2")
	r.m.applyVehicleStatePush(ctx, replayVehicle, &State{VehicleID: replayVehicle, At: r.clock, BatteryLevelPct: 60, OdometerKm: 100})
	r.m.applyDynamicsGNSS(ctx, replayVehicle, &DynamicsGNSS{Latitude: 1, Longitude: 1, TimestampMs: 7})
	if c.get("dynamics.vehicle.gnss|r2") != 1 {
		t.Errorf("garbage gnss time not counted")
	}
}

// GEAR_UNSPECIFIED (0) is "no information" (Rivian's app keeps its last gear): it never blanks or changes the cached gear.
func TestGearUnspecifiedIsNoInformation(t *testing.T) {
	ctx := context.Background()
	r := gearlessRun("R2")
	now := time.Now()
	r.clock = now
	r.m.now = func() time.Time { return now }
	r.m.applyVehicleStatePush(ctx, replayVehicle, &State{VehicleID: replayVehicle, At: now, BatteryLevelPct: 60, OdometerKm: 100})
	send := func(v uint64) {
		r.m.onDriveDynamicsFrame(ctx, replayVehicle, DriveDynamicsFrame{RVM: rvmDriveGear, Value: v, ValueOK: true, Payload: pbVarints(1, v), TimestampMs: now.UnixMilli()})
		now = now.Add(time.Second)
		r.m.now = func() time.Time { return now }
	}
	send(pxD)
	send(0)
	if g := r.cached().Gear; g != "D" {
		t.Fatalf("an unspecified gear changed the cache to %q, want D kept", g)
	}
}
