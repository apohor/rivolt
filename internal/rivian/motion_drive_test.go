package rivian

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/apohor/rivolt/internal/drives"
)

// Parallax enums used below (parallax.go): gear 1 = P, 2 = R, 4 = D; power 1 = sleep, 2 = standby, 3 = ready, 4 = go.
const (
	pxP, pxR, pxD                          = 1, 2, 4
	pxSleep, pxStandby, pxReady, pxPowerGo = 1, 2, 3, 4
)

func evPx(t float64, rvm string, enum uint64, ts float64) corpusEvent {
	return corpusEvent{T: t, Kind: "px", RVM: rvm, Enum: &enum, TS: &ts}
}

func evVS(t, mph, odoMi float64) corpusEvent {
	return corpusEvent{T: t, Kind: "vs", MPH: &mph, Odo: &odoMi}
}

func evFix(t, mph, along float64) corpusEvent {
	return corpusEvent{T: t, Kind: "fix", MPH: &mph, Along: &along}
}

func evOdo(t, odoMi float64) corpusEvent {
	return corpusEvent{T: t, Kind: "vs", Odo: &odoMi}
}

// gearlessCorpus is a generated R2 drive with no gear frame at all (the Dec 2026 shape): parked in P since t=1, woken to go at 60,
// then from t=100 a vehicleState frame every 7 s carrying the odometer, which moves in whole-kilometre steps as an R2's does, and a
// gnss fix every 14 s with the speed rising to cruise. A red light of stopMin minutes (speed 0, still in go) sits half way. Every
// 180 s the cloud replays the old P and the go (a resubscribe). The truck stops at the end and leaves go (ready, then standby, then
// sleep). It returns the events, the miles the odometer rose, and the offsets of the first and last moving frames.
func gearlessCorpus(km int, stopMin float64) (ev []corpusEvent, miles, firstMove, lastMove float64) {
	ev = []corpusEvent{
		{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60},
		evPx(1, rvmDriveGear, pxP, 1),
		evPx(30, rvmPowerState, pxReady, 30),
		evPx(60, rvmPowerState, pxPowerGo, 60),
	}
	t, along, step := 100.0, 0.0, 0
	odo := func() float64 { return float64(int(along/1000)) * kmToMi }
	stopAt := float64(km) * 1000 / 2
	stopped := false
	nextReplay := 280.0
	for int(along/1000) < km {
		mph := math.Min(5+float64(step)*3, 40)
		if !stopped && along >= stopAt {
			// Brake to a stop, wait, go on.
			for _, sp := range []float64{20, 8, 0} {
				ev = append(ev, evFix(t, sp, along), evOdo(t+1, odo()))
				along += sp * 0.44704 * 7
				t += 7
			}
			for w := 0.0; w < stopMin*60; w += 7 {
				ev = append(ev, evOdo(t, odo()))
				t += 7
			}
			stopped, step = true, 0
			mph = 5
		}
		if firstMove == 0 {
			firstMove = t
		}
		if step%2 == 0 {
			ev = append(ev, evFix(t, mph, along))
		}
		ev = append(ev, evOdo(t+1, odo()))
		along += mph * 0.44704 * 7
		t += 7
		step++
		if t >= nextReplay {
			ev = append(ev, evPx(t, rvmDriveGear, pxP, 1), evPx(t, rvmPowerState, pxPowerGo, 60))
			nextReplay += 180
		}
	}
	miles = float64(km) * kmToMi
	ev = append(ev, evFix(t, 3, along), evOdo(t+1, miles))
	lastMove = t + 1 // the last odometer step
	ev = append(ev, evOdo(t+8, miles), evOdo(t+15, miles))
	ev = append(ev, evPx(t+40, rvmPowerState, pxReady, t+40), evPx(t+100, rvmPowerState, pxStandby, t+100), evPx(t+200, rvmPowerState, pxSleep, t+200))
	return ev, miles, firstMove, lastMove
}

func ptrF(v float64) *float64 { return &v }

// closedDrives runs events and returns every drive row as it closed (and any still open at the end, last).
func closedDrives(t *testing.T, r *replayRun, events []corpusEvent) (rows []drives.Drive, open *liveDrive, tr *replaySessions) {
	t.Helper()
	tr = r.trackSessions()
	var cur *liveDrive
	prev := r.onStep
	r.onStep = func(i int, e corpusEvent) {
		prev(i, e)
		d, _ := r.session()
		if d != cur {
			if cur != nil {
				rows = append(rows, r.m.liveDriveRow(replayVehicle, cur))
			}
			cur = d
		}
	}
	r.run(t, events)
	return rows, cur, tr
}

func gearlessRun(model string) *replayRun {
	r := newReplayRun(model)
	r.clock = corpusEpoch
	r.m.now = func() time.Time { return r.clock }
	return r
}

// The Dec 2026 case: power go, speed and the odometer rising, the gear stuck at a stale P the whole way. Exactly one drive, with the
// odometer's distance, from the first moving frame to the last, held open through the red light, closed when the truck leaves go.
func TestGearlessDriveRecordedOnce(t *testing.T) {
	events, miles, firstMove, lastMove := gearlessCorpus(17, 1.5)
	r := gearlessRun("R2")
	rows, open, tr := closedDrives(t, r, events)
	if open != nil {
		t.Fatalf("a drive is still open at the end (opened at t=%v)", tr.Drives)
	}
	if len(rows) != 1 || len(tr.Drives) != 1 {
		t.Fatalf("drives = %d (%v), want exactly one", len(rows), tr.Drives)
	}
	d := rows[0]
	if math.Abs(d.DistanceMi-miles) > 0.01 {
		t.Errorf("distance = %.3f mi, want %.3f (the odometer's rise)", d.DistanceMi, miles)
	}
	off := func(at time.Time) float64 { return at.Sub(corpusEpoch).Seconds() }
	if s := off(d.StartedAt); s < firstMove || s > firstMove+30 {
		t.Errorf("started at t=%v, want the second fix at speed after the first moving frame (%v)", s, firstMove)
	}
	if e := off(d.EndedAt); e != lastMove {
		t.Errorf("ended at t=%v, want the last moving frame (%v), not the close", e, lastMove)
	}
	// The cache and the samples keep what the truck said: P.
	if g := r.cached().Gear; g != "P" {
		t.Errorf("cached gear = %q, want the truck's own P", g)
	}
}

// A stop longer than motionIdleClose in go ends the drive at its last movement; moving on starts a second one.
func TestGearlessDriveLongStopSplits(t *testing.T) {
	events, miles, _, _ := gearlessCorpus(10, 7)
	rows, open, tr := closedDrives(t, gearlessRun("R2"), events)
	if open != nil || len(rows) != 2 {
		t.Fatalf("drives = %d (%v), open %v; want two closed", len(rows), tr.Drives, open != nil)
	}
	if got := rows[0].DistanceMi + rows[1].DistanceMi; math.Abs(got-miles) > 0.01 {
		t.Errorf("distance = %.3f mi in all, want %.3f", got, miles)
	}
	if gap := rows[1].StartedAt.Sub(rows[0].EndedAt); gap < 7*time.Minute {
		t.Errorf("first drive ended %v before the second started, want it to end at the stop's start", gap)
	}
}

// A fresh Parallax P closes a gearless drive at once, and a driving gear mid-drive makes it a normal gear drive (one drive, never two).
func TestGearlessDriveMeetsTheGearPath(t *testing.T) {
	events, _, _, _ := gearlessCorpus(6, 0)
	// Cut the corpus before its stop and add: a fresh D (the gear stream comes back), more driving, then a fresh P.
	var cut []corpusEvent
	var lastT, lastOdo float64
	for _, e := range events {
		if e.Kind == "fix" && *e.MPH == 3 {
			break
		}
		cut = append(cut, e)
		lastT = e.T
		if e.Odo != nil {
			lastOdo = *e.Odo
		}
	}
	cut = append(cut,
		evPx(lastT+1, rvmDriveGear, pxD, lastT+1),
		evFix(lastT+7, 30, 1e5), evOdo(lastT+8, lastOdo+kmToMi),
		evFix(lastT+14, 0, 1e5+50), evOdo(lastT+15, lastOdo+kmToMi),
		evPx(lastT+20, rvmDriveGear, pxP, lastT+20),
	)
	rows, open, tr := closedDrives(t, gearlessRun("R2"), cut)
	if open != nil || len(rows) != 1 {
		t.Fatalf("drives = %d (%v), open %v; want one, closed by the fresh P", len(rows), tr.Drives, open != nil)
	}
	if c := tr.Drives[0][1]; c != lastT+20 {
		t.Errorf("closed at t=%v, want the fresh P (t=%v)", c, lastT+20)
	}
}

// The normal R2 path is unchanged: gear frames open and close the drive; the motion view never marks it gearless.
func TestGearDriveNotGearless(t *testing.T) {
	r := gearlessRun("R2")
	ev := []corpusEvent{
		{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60},
		evPx(10, rvmPowerState, pxPowerGo, 10),
		evPx(20, rvmDriveGear, pxD, 20),
		evVS(27, 20, 0),
		evVS(34, 30, kmToMi),
		evVS(41, 0, kmToMi),
		evPx(45, rvmDriveGear, pxP, 45),
		evVS(52, 0, kmToMi),
	}
	var sawGearless bool
	r.onStep = func(int, corpusEvent) {
		if d, _ := r.session(); d != nil && d.gearless {
			sawGearless = true
		}
	}
	rows, open, tr := closedDrives(t, r, ev)
	if open != nil || len(rows) != 1 {
		t.Fatalf("drives %v, open %v; want one closed", tr.Drives, open != nil)
	}
	if sawGearless {
		t.Error("a drive opened by a reported D was marked gearless")
	}
	if tr.Drives[0][0] != 20 || tr.Drives[0][1] != 45 {
		t.Errorf("drive %v, want opened by the D (20) and closed by the P (45)", tr.Drives[0])
	}
}

// Noise that must not open a drive: a parked truck in go whose GPS speed wanders (single jumps, and pairs under
// motionOpenSpeedMph) with the odometer still; speed in ready, standby and sleep; a truck charging in go with a stale speed.
func TestMotionNoiseOpensNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   []corpusEvent
	}{
		{"speed while not in go", []corpusEvent{
			evPx(1, rvmDriveGear, pxP, 1),
			evPx(5, rvmPowerState, pxReady, 5),
			evVS(10, 20, 0), evVS(17, 25, kmToMi), evVS(24, 30, 2*kmToMi),
			evPx(30, rvmPowerState, pxStandby, 30),
			evVS(37, 20, 3*kmToMi), evVS(44, 25, 4*kmToMi),
			evPx(50, rvmPowerState, pxSleep, 50),
			evVS(57, 20, 5*kmToMi), evVS(64, 25, 6*kmToMi),
		}},
		{"charging in go, stale speed", []corpusEvent{
			evPx(1, rvmDriveGear, pxP, 1),
			evPx(5, rvmPowerState, pxPowerGo, 5),
			{T: 10, Kind: "vs", CS: "charging_active", Status: "chrgr_sts_connected_charging", KW: ptrF(7), SoC: 61},
			evVS(17, 25, 0), evVS(24, 25, 0), evVS(31, 25, 0),
			{T: 38, Kind: "vs", CS: "charging_active", Status: "chrgr_sts_connected_charging", KW: ptrF(7), SoC: 62},
			evVS(45, 25, 0),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := append([]corpusEvent{{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60}}, tc.ev...)
			if tc.name == "charging in go, stale speed" {
				ev[0].CS, ev[0].Status = "charging_active", "chrgr_sts_connected_charging"
			}
			rows, open, tr := closedDrives(t, gearlessRun("R2"), ev)
			if len(rows) != 0 || open != nil {
				t.Fatalf("drives %v: noise opened a drive", tr.Drives)
			}
			for _, c := range tr.Charges {
				if c[1] != -1 {
					t.Errorf("charges %v: the stale speed closed a charge", tr.Charges)
				}
			}
		})
	}
}

// drivesHooked is how many drive close hooks the monitor fired (hookOnce records each synchronously).
func drivesHooked(m *StateMonitor) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for k := range m.hooksFired {
		if strings.HasPrefix(k, "d|") {
			n++
		}
	}
	return n
}

func hookedRun(model string) *replayRun {
	r := gearlessRun(model)
	r.m.driveCloseHook = func(context.Context, drives.Drive) {}
	return r
}

func parkedInGo() []corpusEvent {
	return []corpusEvent{
		{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60},
		evPx(1, rvmDriveGear, pxP, 1),
		evPx(5, rvmPowerState, pxPowerGo, 5),
	}
}

// A parked truck in go whose GPS wanders, through the gnss feed and the vehicleState frames in between that repeat the cached speed:
// single jumps, pairs at speed a few metres apart, pairs under motionOpenSpeedMph, one vehicleState reading at speed followed by still
// frames; the odometer never moves. No drive, no close hook.
func TestGPSDriftInGoOpensNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   []corpusEvent
	}{
		{"one gnss jump", []corpusEvent{evFix(100, 9, 3)}},
		{"gnss pairs a few metres apart", []corpusEvent{
			evFix(100, 9, 3), evFix(114, 12, -4), evFix(128, 15, 6), evFix(142, 8, 0), evFix(156, 20, 30), evFix(170, 7, 2)}},
		{"slow gnss pairs", []corpusEvent{evFix(100, 4, 0), evFix(114, 5, 60), evFix(128, 5.9, 130), evFix(142, 3, 160)}},
		{"one vehicleState speed", []corpusEvent{evVS(100, 9, 0)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := append(parkedInGo(), tc.ev...)
			for tt := 107.0; tt < 800; tt += 15 {
				if tt > ev[len(ev)-1].T {
					ev = append(ev, evOdo(tt, 0))
				}
			}
			ev = append(ev, evPx(810, rvmPowerState, pxReady, 810), evOdo(820, 0))
			r := hookedRun("R2")
			rows, open, tr := closedDrives(t, r, ev)
			if len(tr.Drives) != 0 || open != nil || len(rows) != 0 {
				t.Errorf("drives %v: GPS drift opened a drive", tr.Drives)
			}
			if n := drivesHooked(r.m); n != 0 {
				t.Errorf("%d drive close hooks fired", n)
			}
		})
	}
}

// Motion the odometer never confirms (two fixes far enough apart, then nothing) may open a drive, but it writes no row and fires no
// close hook.
func TestGearlessDriveWithoutOdometerIsPhantom(t *testing.T) {
	ev := append(parkedInGo(), evFix(100, 10, 0), evOdo(101, 0), evFix(114, 10, 70), evOdo(115, 0), evFix(128, 4, 120), evOdo(129, 0),
		evPx(140, rvmPowerState, pxReady, 140), evOdo(150, 0))
	r := hookedRun("R2")
	var phantom bool
	r.onStep = func(int, corpusEvent) {
		if d, _ := r.session(); d != nil {
			phantom = d.motionPhantom()
		}
	}
	_, open, tr := closedDrives(t, r, ev)
	if open != nil || len(tr.Drives) != 1 {
		t.Fatalf("drives %v, open %v; want the motion drive opened and closed", tr.Drives, open != nil)
	}
	if !phantom {
		t.Error("a gearless drive with no odometer rise is not a phantom: it would write a row")
	}
	if n := drivesHooked(r.m); n != 0 {
		t.Errorf("%d drive close hooks fired for motion the odometer never confirmed", n)
	}
}

// R2 gear drive parked by a fresh Parallax P while the cache still holds the last gnss speed and the truck stays in go; frames
// without a speed (doors, climate) follow for minutes. The drive closes once at the P and is never resumed.
func TestStaleSpeedAfterParallaxParkOpensNothing(t *testing.T) {
	ev := []corpusEvent{
		{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60},
		evPx(10, rvmPowerState, pxPowerGo, 10),
		evPx(20, rvmDriveGear, pxD, 20),
		evFix(27, 20, 0), evOdo(27, 0),
		evFix(34, 30, 90), evOdo(34, kmToMi),
		evFix(41, 12, 180), evOdo(41, 2*kmToMi),
		evPx(45, rvmDriveGear, pxP, 45),
	}
	for tt := 55.0; tt < 1200; tt += 15 {
		ev = append(ev, corpusEvent{T: tt, Kind: "vs", SoC: 60})
	}
	ev = append(ev, evPx(1210, rvmPowerState, pxReady, 1210), corpusEvent{T: 1230, Kind: "vs", SoC: 60})
	r := hookedRun("R2")
	rows, open, tr := closedDrives(t, r, ev)
	if open != nil || len(tr.Drives) != 1 || tr.Drives[0] != [2]float64{20, 45} {
		t.Fatalf("drives %v, open %v; want one, 20 to 45", tr.Drives, open != nil)
	}
	if end := rows[len(rows)-1].EndedAt.Sub(corpusEpoch).Seconds(); end > 45 {
		t.Errorf("ended at t=%v, want by the P (45)", end)
	}
	if n := drivesHooked(r.m); n != 1 {
		t.Errorf("%d drive close hooks, want 1", n)
	}
}

// R1, gear from vehicleState: the parking frame carries a stale speed (the blackout case) and later frames carry none. The drive
// closes once at the P (after the close debounce) and is not resumed by the stale speed.
func TestR1StaleSpeedParkOpensNothing(t *testing.T) {
	ev := []corpusEvent{
		{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), Gear: "P", Power: "go", CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60},
		{T: 20, Kind: "vs", Gear: "D", MPH: ptrF(10), Odo: ptrF(0.1), SoC: 60},
		{T: 30, Kind: "vs", Gear: "D", MPH: ptrF(30), Odo: ptrF(0.5), SoC: 60},
		{T: 40, Kind: "vs", Gear: "P", MPH: ptrF(12), Odo: ptrF(1.0), SoC: 59},
	}
	for tt := 52.0; tt < 600; tt += 12 {
		ev = append(ev, corpusEvent{T: tt, Kind: "vs", Gear: "P", SoC: 59})
	}
	ev = append(ev, corpusEvent{T: 610, Kind: "vs", Gear: "P", Power: "ready", SoC: 59}, corpusEvent{T: 625, Kind: "vs", Gear: "P", Power: "ready", SoC: 59})
	r := hookedRun("R1T")
	_, open, tr := closedDrives(t, r, ev)
	if open != nil || len(tr.Drives) != 1 || tr.Drives[0][1] > 52 {
		t.Fatalf("drives %v, open %v; want one, closed by t=52", tr.Drives, open != nil)
	}
	if n := drivesHooked(r.m); n != 1 {
		t.Errorf("%d drive close hooks, want 1", n)
	}
}

// Leaving go closes a gearless drive on that frame, even while the cached speed still reads driving.
func TestGearlessDriveClosesOnLeavingGo(t *testing.T) {
	events, _, _, _ := gearlessCorpus(4, 0)
	var cut []corpusEvent
	var lastT float64
	for _, e := range events {
		if e.Kind == "fix" && *e.MPH == 3 {
			break
		}
		cut = append(cut, e)
		lastT = e.T
	}
	cut = append(cut, evPx(lastT+2, rvmPowerState, pxReady, lastT+2))
	_, open, tr := closedDrives(t, gearlessRun("R2"), cut)
	if open != nil || len(tr.Drives) != 1 || tr.Drives[0][1] != lastT+2 {
		t.Fatalf("drives %v, open %v; want one closed by leaving go at t=%v", tr.Drives, open != nil, lastT+2)
	}
}

// Plugging in after a stop closes a gearless drive at its last movement, not at the plug-in.
func TestGearlessDriveClosedByChargingEndsAtLastMove(t *testing.T) {
	events, _, _, _ := gearlessCorpus(4, 0)
	var cut []corpusEvent
	var lastT, lastMove float64
	for _, e := range events {
		if e.Kind == "fix" && *e.MPH == 3 {
			break
		}
		cut = append(cut, e)
		lastT = e.T
		if e.Kind == "fix" {
			lastMove = e.T
		}
	}
	cut = append(cut, evFix(lastT+7, 0, 1e5))
	for tt := lastT + 14; tt < lastT+180; tt += 7 {
		cut = append(cut, corpusEvent{T: tt, Kind: "vs", SoC: 59})
	}
	cut = append(cut, corpusEvent{T: lastT + 180, Kind: "vs", CS: "charging_active", Status: "chrgr_sts_connected_charging", KW: ptrF(7), SoC: 59},
		corpusEvent{T: lastT + 187, Kind: "vs", CS: "charging_active", Status: "chrgr_sts_connected_charging", KW: ptrF(7), SoC: 59})
	rows, open, tr := closedDrives(t, gearlessRun("R2"), cut)
	if open != nil || len(rows) != 1 {
		t.Fatalf("drives %v, open %v; want one closed by the plug-in", tr.Drives, open != nil)
	}
	if end := rows[0].EndedAt.Sub(corpusEpoch).Seconds(); end > lastMove+7 {
		t.Errorf("ended at t=%v, want the last movement (t=%v), not the plug-in (t=%v)", end, lastMove, lastT+180)
	}
}

// R1: vehicleState gives the gear, and a P while the truck is still in go ends the drive as before (a gear drive is never held).
func TestR1ParkInGoClosesAsBefore(t *testing.T) {
	m := NewStateMonitor(nil, nil)
	ctx := context.Background()
	t0 := time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)
	frame := func(sec int, gear string, mph, km float64) *State {
		at := t0.Add(time.Duration(sec) * time.Second)
		return &State{VehicleID: "v", At: at, Gear: gear, PowerState: "go", SpeedKph: mph / kphToMi, OdometerKm: km,
			Latitude: float64(sec) * 5 / 111320, Longitude: 1, LocationFixAt: at, ownFix: true, ownFixKph: mph / kphToMi}
	}
	var prev *State
	for _, f := range []*State{frame(0, "P", 0, 100), frame(5, "D", 0, 100), frame(10, "D", 30, 100.5), frame(20, "D", 20, 101), frame(30, "P", 0, 101.2)} {
		m.recordFrame(ctx, "v", prev, f, true)
		prev = f
	}
	s := m.sessions["v"]
	if s.drive != nil || s.lastClosed == nil || s.driveCounter != 1 {
		t.Fatalf("want one drive, closed by the P: open %v, counter %d", s.drive != nil, s.driveCounter)
	}
	if s.lastClosed.gearless {
		t.Error("an R1 gear drive was marked gearless")
	}
	// Still in go, rolling again in P (a stale gear): a new gearless drive opens; no double count with the closed one.
	for _, f := range []*State{frame(200, "P", 10, 101.2), frame(207, "P", 20, 102.2)} {
		m.recordFrame(ctx, "v", prev, f, true)
		prev = f
	}
	if s.drive == nil || !s.drive.gearless || s.driveCounter != 2 {
		t.Fatalf("want a second, gearless drive: %+v counter %d", s.drive, s.driveCounter)
	}
	if got := driveDistanceMi(s.drive); math.Abs(got-1.0*kmToMi) > 0.001 {
		t.Errorf("second drive distance = %.3f, want 1 km from where it stood", got)
	}
}

// Any replica that takes the truck over keeps the drive gearless and knows when it last moved (design for N replicas).
func TestGearlessStateSurvivesSnapshot(t *testing.T) {
	at := time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)
	s := &liveSessions{drive: &liveDrive{id: "d1", number: 1, startedAt: at, endAt: at.Add(time.Minute), gearless: true, lastMovedAt: at.Add(50 * time.Second)}}
	got := liveSessionsFromSnapshot(s.snapshot())
	if got.drive == nil || !got.drive.gearless || !got.drive.lastMovedAt.Equal(at.Add(50*time.Second)) {
		t.Fatalf("restored drive = %+v, want gearless with its last movement", got.drive)
	}
}

// A follower (shared_feed.go) records the streaming monitor's frames but never sees its Parallax gear. When the streaming monitor's
// gearless drive closes on a fresh Parallax P, the follower's is still open; the power frame leaving go must reach it and close it.
func TestFollowerGearlessDriveClosesOnLeavingGo(t *testing.T) {
	src, fol, srcRun, _ := sharedPair(t)
	src.parallaxDriveDynamics = true
	listed(fol, "v1")
	if !fol.EnsureFed("v1", src, srcRun) {
		t.Fatal("no fed run started")
	}
	waitFor(t, "the follower to subscribe to the feed", func() bool { return src.feeds.followers("v1") == 1 })
	ctx := context.Background()
	t0 := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	var prev *State
	for i, km := range []float64{100, 100, 100.4, 101} {
		at := t0.Add(time.Duration(i*14) * time.Second)
		f := &State{VehicleID: "v1", At: at, Gear: "P", PowerState: "go", SpeedKph: 30 / kphToMi, OdometerKm: km,
			Latitude: float64(i) * 200 / 111320, Longitude: 1, LocationFixAt: at, ChargerState: "sna", ownFix: true, ownFixKph: 30 / kphToMi}
		src.mu.Lock()
		src.cache["v1"] = f
		src.mu.Unlock()
		src.recordFrame(ctx, "v1", prev, f, true)
		prev = f
	}
	open := func(m *StateMonitor) bool {
		m.sessMu.Lock()
		defer m.sessMu.Unlock()
		s := m.sessions["v1"]
		return s != nil && s.drive != nil && s.drive.gearless
	}
	if !open(src) {
		t.Fatal("the streaming monitor opened no gearless drive")
	}
	waitFor(t, "the follower to open its gearless drive", func() bool { return open(fol) })

	// A fresh Parallax P closes the streaming monitor's drive on its next frame; the follower only gets the frame.
	src.onDriveDynamicsFrame(ctx, "v1", DriveDynamicsFrame{RVM: rvmDriveGear, Value: pxP, ValueOK: true, TimestampMs: time.Now().UnixMilli()})
	still := *prev
	still.At, still.SpeedKph = time.Now().UTC(), 0
	src.mu.Lock()
	src.cache["v1"] = &still
	src.mu.Unlock()
	src.recordFrame(ctx, "v1", prev, &still, true)
	if open(src) {
		t.Fatal("the fresh P did not close the streaming monitor's drive")
	}
	time.Sleep(100 * time.Millisecond)
	if !open(fol) {
		t.Fatal("the follower closed without the power frame: this test no longer covers the gap")
	}
	src.onDriveDynamicsFrame(ctx, "v1", DriveDynamicsFrame{RVM: rvmPowerState, Value: pxReady, ValueOK: true, TimestampMs: time.Now().UnixMilli()})
	waitFor(t, "the follower to close its drive on leaving go", func() bool { return !open(fol) })
}

// vsFix is a vehicleState push carrying a fresh GNSS fix at metres along the harness track, with gnssSpeed 0 (a stopped truck), and
// optionally an odometer (km over corpusOdoKm).
func vsFix(r *replayRun, sec, along, odoKm float64) {
	r.clock = r.at(sec)
	st := &State{VehicleID: replayVehicle, At: r.clock, LocationFixAt: r.clock, Latitude: along / 111320, Longitude: 1, SpeedKph: 0}
	if odoKm > 0 {
		st.OdometerKm = corpusOdoKm + odoKm
	}
	r.m.applyVehicleStatePush(context.Background(), replayVehicle, st)
}

// A (review probe): R2 gear drive closed by a fresh Parallax P; the cache keeps the last gnss speed (12 mph). 35 s after the P a vehicleState
// push carries the late whole-km odometer step and a fresh GNSS fix (same spot, gnssSpeed 0). Then vehicleState fixes every 15 s.
func TestLateOdometerStepAfterParkOpensNothing(t *testing.T) {
	ev := []corpusEvent{
		{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60},
		evPx(10, rvmPowerState, pxPowerGo, 10),
		evPx(20, rvmDriveGear, pxD, 20),
		evFix(27, 20, 0), evOdo(27, 0),
		evFix(34, 30, 90), evOdo(34, kmToMi),
		evFix(41, 12, 180), evOdo(41, 2*kmToMi),
		evPx(45, rvmDriveGear, pxP, 45),
	}
	r := hookedRun("R2")
	r.run(t, ev)
	vsFix(r, 80, 180, 3)
	for tt := 95.0; tt < 1200; tt += 15 {
		vsFix(r, tt, 180, 0)
	}
	r.run(t, []corpusEvent{evPx(1210, rvmPowerState, pxReady, 1210), {T: 1230, Kind: "vs", SoC: 60}})
	s := r.m.sessions[replayVehicle]
	t.Logf("driveCounter=%d hooks=%d open=%v", s.driveCounter, drivesHooked(r.m), s.drive != nil)
	if lc := s.lastClosed; lc != nil {
		row := r.m.liveDriveRow(replayVehicle, lc)
		t.Logf("lastClosed id=%s start=%v end=%v miles=%.2f gearless=%v phantom=%v", lc.id, row.StartedAt.Sub(corpusEpoch), row.EndedAt.Sub(corpusEpoch), lc.endOdoMi-lc.startOdoMi, lc.gearless, lc.motionPhantom())
	}
	if s.driveCounter != 1 || drivesHooked(r.m) != 1 {
		t.Errorf("want 1 drive and 1 hook (main), got %d drives, %d hooks", s.driveCounter, drivesHooked(r.m))
	}
}

// B (review probe): gearless drive, then the Parallax gnss feed goes quiet and the truck stands in go for 20 min; vehicleState keeps sending
// fresh fixes at the same spot with gnssSpeed 0 (merge keeps the cached cruise speed). Want: closed by motionIdleClose, end at the last move.
func TestStoppedVehicleStateFixesDoNotHoldGearlessDrive(t *testing.T) {
	events, _, _, _ := gearlessCorpus(4, 0)
	var cut []corpusEvent
	var lastT, lastMove, lastAlong float64
	for _, e := range events {
		if e.Kind == "fix" && *e.MPH == 3 {
			break
		}
		cut = append(cut, e)
		lastT = e.T
		if e.Kind == "fix" {
			lastMove, lastAlong = e.T, *e.Along
		}
	}
	r := hookedRun("R2")
	r.run(t, cut)
	for tt := lastT + 7; tt < lastT+1200; tt += 7 {
		vsFix(r, tt, lastAlong, 0)
	}
	r.run(t, []corpusEvent{evPx(lastT+1210, rvmPowerState, pxReady, lastT+1210), {T: lastT + 1220, Kind: "vs", SoC: 59}})
	s := r.m.sessions[replayVehicle]
	t.Logf("driveCounter=%d hooks=%d open=%v lastMove=%v lastT=%v", s.driveCounter, drivesHooked(r.m), s.drive != nil, lastMove, lastT)
	if s.driveCounter != 1 || s.lastClosed == nil {
		t.Fatalf("want the one gearless drive, closed: counter %d, closed %v", s.driveCounter, s.lastClosed != nil)
	}
	if lc := s.lastClosed; lc != nil {
		row := r.m.liveDriveRow(replayVehicle, lc)
		end := row.EndedAt.Sub(corpusEpoch).Seconds()
		t.Logf("closed end t=%v (last move t=%v)", end, lastMove)
		if end > lastT+60 {
			t.Errorf("drive end t=%v held %v s past the stop by stale speed on vehicleState fixes", end, end-lastT)
		}
	}
}

// A2 (review probe): as A, but Parallax gnss keeps its 60 s cadence after the park (speed 0, a metre off the vehicleState spot), first at t=100.
func TestLateOdometerStepAfterParkWithGnssOpensNothing(t *testing.T) {
	ev := []corpusEvent{
		{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60},
		evPx(10, rvmPowerState, pxPowerGo, 10),
		evPx(20, rvmDriveGear, pxD, 20),
		evFix(27, 20, 0), evOdo(27, 0),
		evFix(34, 30, 90), evOdo(34, kmToMi),
		evFix(41, 12, 180), evOdo(41, 2*kmToMi),
		evPx(45, rvmDriveGear, pxP, 45),
	}
	r := hookedRun("R2")
	r.run(t, ev)
	vsFix(r, 80, 180, 3)
	for tt := 100.0; tt < 1200; tt += 60 {
		r.run(t, []corpusEvent{evFix(tt, 0, 181)})
		vsFix(r, tt+15, 180, 0)
	}
	r.run(t, []corpusEvent{evPx(1210, rvmPowerState, pxReady, 1210), {T: 1230, Kind: "vs", SoC: 60}})
	s := r.m.sessions[replayVehicle]
	t.Logf("driveCounter=%d hooks=%d open=%v", s.driveCounter, drivesHooked(r.m), s.drive != nil)
	if lc := s.lastClosed; lc != nil {
		row := r.m.liveDriveRow(replayVehicle, lc)
		t.Logf("lastClosed start=%v end=%v miles=%.2f gearless=%v", row.StartedAt.Sub(corpusEpoch), row.EndedAt.Sub(corpusEpoch), lc.endOdoMi-lc.startOdoMi, lc.gearless)
	}
	if s.driveCounter != 1 || drivesHooked(r.m) != 1 {
		t.Errorf("want 1 drive and 1 hook (main), got %d drives, %d hooks", s.driveCounter, drivesHooked(r.m))
	}
}

// B2 (review probe): as B, but Parallax gnss keeps a 60 s cadence at the stop: speed 0 at the same coordinates vehicleState reports.
func TestStoppedFixesWithGnssDoNotHoldGearlessDrive(t *testing.T) {
	events, _, _, _ := gearlessCorpus(4, 0)
	var cut []corpusEvent
	var lastT, lastAlong float64
	for _, e := range events {
		if e.Kind == "fix" && *e.MPH == 3 {
			break
		}
		cut = append(cut, e)
		lastT = e.T
		if e.Kind == "fix" {
			lastAlong = *e.Along
		}
	}
	r := hookedRun("R2")
	r.run(t, cut)
	for tt := lastT + 7; tt < lastT+1200; tt += 7 {
		if int(tt-lastT)%63 == 0 {
			r.run(t, []corpusEvent{evFix(tt, 0, lastAlong)})
			continue
		}
		vsFix(r, tt, lastAlong, 0)
	}
	r.run(t, []corpusEvent{evPx(lastT+1210, rvmPowerState, pxReady, lastT+1210), {T: lastT + 1220, Kind: "vs", SoC: 59}})
	s := r.m.sessions[replayVehicle]
	if s.driveCounter != 1 || s.lastClosed == nil {
		t.Fatalf("want the one gearless drive, closed: counter %d, closed %v", s.driveCounter, s.lastClosed != nil)
	}
	if lc := s.lastClosed; lc != nil {
		end := r.m.liveDriveRow(replayVehicle, lc).EndedAt.Sub(corpusEpoch).Seconds()
		t.Logf("closed end t=%v (stop t=%v) cache mph=%.1f", end, lastT, r.cached().SpeedKph*kphToMi)
		if end > lastT+60 {
			t.Errorf("drive end held %v s past the stop", end-lastT)
		}
	}
}

// C (review probe): R1 blackout park (P frame with a stale 12 mph); 30 s later a vehicleState frame with a fresh GNSS fix (same spot, gnssSpeed 0)
// and a final odometer reading 0.1 mi above the parking frame's.
func TestR1LateOdometerAfterParkOpensNothing(t *testing.T) {
	ev := []corpusEvent{
		{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), Gear: "P", Power: "go", CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60},
		{T: 20, Kind: "vs", Gear: "D", MPH: ptrF(10), Odo: ptrF(0.1), SoC: 60},
		{T: 30, Kind: "vs", Gear: "D", MPH: ptrF(30), Odo: ptrF(0.5), SoC: 60},
		{T: 40, Kind: "vs", Gear: "P", MPH: ptrF(12), Odo: ptrF(1.0), SoC: 59},
		{T: 52, Kind: "vs", Gear: "P", SoC: 59},
		{T: 64, Kind: "vs", Gear: "P", SoC: 59},
	}
	r := hookedRun("R1T")
	r.run(t, ev)
	vsFix(r, 70, 0, 1.1/kmToMi)
	for tt := 82.0; tt < 600; tt += 12 {
		vsFix(r, tt, 0, 0)
	}
	r.run(t, []corpusEvent{{T: 610, Kind: "vs", Gear: "P", Power: "ready", SoC: 59}, {T: 625, Kind: "vs", Gear: "P", Power: "ready", SoC: 59}})
	s := r.m.sessions[replayVehicle]
	t.Logf("driveCounter=%d hooks=%d open=%v", s.driveCounter, drivesHooked(r.m), s.drive != nil)
	if lc := s.lastClosed; lc != nil {
		row := r.m.liveDriveRow(replayVehicle, lc)
		t.Logf("lastClosed start=%v end=%v miles=%.2f gearless=%v", row.StartedAt.Sub(corpusEpoch), row.EndedAt.Sub(corpusEpoch), lc.endOdoMi-lc.startOdoMi, lc.gearless)
	}
	if s.driveCounter != 1 || drivesHooked(r.m) != 1 {
		t.Errorf("want 1 drive and 1 hook (main), got %d drives, %d hooks", s.driveCounter, drivesHooked(r.m))
	}
}

// vsPush is one vehicleState push with a fresh fix at along metres, the push's own gnssSpeed (mph, 0 = absent/0) and an odometer
// (miles over the corpus start, <0 = none).
func vsPush(r *replayRun, sec, along, mph, odoMi float64) {
	r.clock = r.at(sec)
	st := &State{VehicleID: replayVehicle, At: r.clock, LocationFixAt: r.clock, Latitude: along / 111320, Longitude: 1, SpeedKph: mph / kphToMi}
	if odoMi >= 0 {
		st.OdometerKm = corpusOdoKm + odoMi/kmToMi
	}
	r.m.applyVehicleStatePush(context.Background(), replayVehicle, st)
}

// mode 1: the odometer pushes also carry the fix and the real speed. mode 2: they carry the fix with gnssSpeed 0 (speed not in the
// push). mode 3: odometer pushes unchanged (no fix), plus location-only pushes (speed 0) every 3 s between them.
func runGearlessWithVSFixes(t *testing.T, mode int) {
	events, miles, firstMove, lastMove := gearlessCorpus(17, 1.5)
	r := gearlessRun("R2")
	var lastFixT, lastAlong, lastMph float64
	haveFix := false
	for _, e := range events {
		if e.Kind == "fix" {
			lastFixT, lastAlong, lastMph, haveFix = e.T, *e.Along, *e.MPH, true
			r.run(t, []corpusEvent{e})
			continue
		}
		isOdo := e.Kind == "vs" && e.Odo != nil && e.MPH == nil && e.Gear == "" && e.Power == "" && e.T >= 100
		if !isOdo || !haveFix {
			r.run(t, []corpusEvent{e})
			continue
		}
		along := func(T float64) float64 { return lastAlong + lastMph*0.44704*(T-lastFixT) }
		switch mode {
		case 1:
			vsPush(r, e.T, along(e.T), lastMph, *e.Odo)
		case 2:
			vsPush(r, e.T, along(e.T), 0, *e.Odo)
		case 3:
			r.run(t, []corpusEvent{e})
			vsPush(r, e.T+3, along(e.T+3), 0, -1)
		}
	}
	s := r.m.sessions[replayVehicle]
	t.Logf("mode %d: driveCounter=%d hooks=%d open=%v miles=%.2f firstMove=%v lastMove=%v", mode, s.driveCounter, drivesHooked(r.m), s.drive != nil, miles, firstMove, lastMove)
	if lc := s.lastClosed; lc != nil {
		row := r.m.liveDriveRow(replayVehicle, lc)
		t.Logf("lastClosed start=%v end=%v dist=%.2f gearless=%v", row.StartedAt.Sub(corpusEpoch).Seconds(), row.EndedAt.Sub(corpusEpoch).Seconds(), row.DistanceMi, lc.gearless)
	}
	if s.driveCounter != 1 {
		t.Errorf("mode %d: want 1 drive, got %d", mode, s.driveCounter)
	}
}

func TestGearlessDriveWithVehicleStateFixesWithSpeed(t *testing.T) { runGearlessWithVSFixes(t, 1) }
func TestGearlessDriveWithVehicleStateFixesNoSpeed(t *testing.T)   { runGearlessWithVSFixes(t, 2) }
func TestGearlessDriveWithLocationOnlyPushes(t *testing.T)         { runGearlessWithVSFixes(t, 3) }

// N4: gearless drive closes on leaving go; power back to go 30 s later; a late whole-km odometer step 10 s after that, no fix; truck
// stands in go 10 min.
func TestLateOdometerAfterLeavingGoAndBackOpensNothing(t *testing.T) {
	events, _, _, _ := gearlessCorpus(4, 0)
	var cut []corpusEvent
	var lastT, lastOdo float64
	for _, e := range events {
		if e.Kind == "fix" && *e.MPH == 3 {
			break
		}
		cut = append(cut, e)
		lastT = e.T
		if e.Odo != nil {
			lastOdo = *e.Odo
		}
	}
	r := hookedRun("R2")
	r.run(t, cut)
	r.run(t, []corpusEvent{evPx(lastT+10, rvmPowerState, pxReady, lastT+10)})
	s := r.m.sessions[replayVehicle]
	t.Logf("after ready: counter=%d open=%v", s.driveCounter, s.drive != nil)
	r.run(t, []corpusEvent{evPx(lastT+40, rvmPowerState, pxPowerGo, lastT+40), evOdo(lastT+50, lastOdo+kmToMi)})
	for tt := lastT + 57; tt < lastT+660; tt += 7 {
		r.run(t, []corpusEvent{evOdo(tt, lastOdo+kmToMi)})
	}
	r.run(t, []corpusEvent{evPx(lastT+700, rvmPowerState, pxReady, lastT+700)})
	t.Logf("driveCounter=%d hooks=%d open=%v", s.driveCounter, drivesHooked(r.m), s.drive != nil)
	if lc := s.lastClosed; lc != nil {
		row := r.m.liveDriveRow(replayVehicle, lc)
		t.Logf("lastClosed start=%v end=%v dist=%.2f gearless=%v phantom=%v", row.StartedAt.Sub(corpusEpoch).Seconds(), row.EndedAt.Sub(corpusEpoch).Seconds(), row.DistanceMi, lc.gearless, lc.motionPhantom())
	}
	if s.driveCounter != 1 {
		t.Errorf("want 1 drive, got %d", s.driveCounter)
	}
}

// A3: as A, but the late whole-km step comes on a vehicleState push with no fix (odometer only).
func TestLateOdometerNoFixAfterParallaxParkOpensNothing(t *testing.T) {
	ev := []corpusEvent{
		{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60},
		evPx(10, rvmPowerState, pxPowerGo, 10),
		evPx(20, rvmDriveGear, pxD, 20),
		evFix(27, 20, 0), evOdo(27, 0),
		evFix(34, 30, 90), evOdo(34, kmToMi),
		evFix(41, 12, 180), evOdo(41, 2*kmToMi),
		evPx(45, rvmDriveGear, pxP, 45),
		evOdo(80, 3*kmToMi),
	}
	for tt := 95.0; tt < 1200; tt += 15 {
		ev = append(ev, evOdo(tt, 3*kmToMi))
	}
	ev = append(ev, evPx(1210, rvmPowerState, pxReady, 1210), corpusEvent{T: 1230, Kind: "vs", SoC: 60})
	r := hookedRun("R2")
	r.run(t, ev)
	s := r.m.sessions[replayVehicle]
	t.Logf("driveCounter=%d hooks=%d", s.driveCounter, drivesHooked(r.m))
	if s.driveCounter != 1 || drivesHooked(r.m) != 1 {
		t.Errorf("want 1 drive and 1 hook, got %d drives, %d hooks", s.driveCounter, drivesHooked(r.m))
	}
}

// C2: R1 park on vehicleState P while a gnss fix at speed is recent (R1 with Parallax gnss), then an odometer-only push.
func TestR1LateOdometerNoFixAfterParkOpensNothing(t *testing.T) {
	ev := []corpusEvent{
		{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), Gear: "P", Power: "go", CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60},
		{T: 20, Kind: "vs", Gear: "D", MPH: ptrF(10), Odo: ptrF(0.1), SoC: 60},
		evFix(25, 25, 100),
		{T: 30, Kind: "vs", Gear: "D", MPH: ptrF(30), Odo: ptrF(0.5), SoC: 60},
		evFix(38, 12, 400),
		{T: 40, Kind: "vs", Gear: "P", Odo: ptrF(1.0), SoC: 59},
		{T: 52, Kind: "vs", Gear: "P", SoC: 59},
		evOdo(70, 1.1),
	}
	for tt := 82.0; tt < 600; tt += 12 {
		ev = append(ev, evOdo(tt, 1.1))
	}
	ev = append(ev, corpusEvent{T: 610, Kind: "vs", Gear: "P", Power: "ready", SoC: 59})
	r := hookedRun("R1T")
	r.run(t, ev)
	s := r.m.sessions[replayVehicle]
	t.Logf("driveCounter=%d hooks=%d", s.driveCounter, drivesHooked(r.m))
	if s.driveCounter != 1 || drivesHooked(r.m) != 1 {
		t.Errorf("want 1 drive and 1 hook, got %d drives, %d hooks", s.driveCounter, drivesHooked(r.m))
	}
}

// A fix at speed from before a park and one after it are not two fixes in a row of one movement: no drive.
func TestFixesAcrossAParkOpenNothing(t *testing.T) {
	ev := []corpusEvent{
		{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60},
		evPx(10, rvmPowerState, pxPowerGo, 10),
		evPx(20, rvmDriveGear, pxD, 20),
		evFix(27, 20, 0), evOdo(27, 0),
		evFix(34, 30, 90), evOdo(34, kmToMi),
		evFix(41, 12, 180), evOdo(41, 2*kmToMi),
		evPx(45, rvmDriveGear, pxP, 45),
		evFix(80, 10, 260),
	}
	for tt := 95.0; tt < 600; tt += 15 {
		ev = append(ev, evOdo(tt, 2*kmToMi))
	}
	ev = append(ev, evPx(610, rvmPowerState, pxReady, 610), evOdo(620, 2*kmToMi))
	r := hookedRun("R2")
	r.run(t, ev)
	s := r.m.sessions[replayVehicle]
	if s.driveCounter != 1 || drivesHooked(r.m) != 1 {
		t.Errorf("want 1 drive and 1 hook, got %d drives, %d hooks", s.driveCounter, drivesHooked(r.m))
	}
}

// With no drive closed before it (nothing recorded yet, or a new replica), a reported park still vetoes motion from before it: a late
// odometer step after the park, or a fix after it paired with one before it, opens nothing.
func TestParkVetoWithoutAClosedDrive(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after []corpusEvent
		odo   float64 // the odometer the frames after read (a rise after a fix at speed past the park is real motion)
	}{
		{"late odometer step", []corpusEvent{evOdo(80, kmToMi)}, kmToMi},
		{"fix after the park", []corpusEvent{evFix(80, 10, 280)}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := append(parkedInGo(), evFix(41, 12, 200), evOdo(42, 0), evPx(45, rvmDriveGear, pxP, 45))
			ev = append(ev, tc.after...)
			for tt := 95.0; tt < 400; tt += 15 {
				ev = append(ev, evOdo(tt, tc.odo))
			}
			r := hookedRun("R2")
			r.run(t, ev)
			if s := r.m.sessions[replayVehicle]; s.driveCounter != 0 {
				t.Errorf("want no drive, got %d", s.driveCounter)
			}
		})
	}
}

// Two drift spikes at speed on a parked truck in go, 90 s and 60 m apart, with still fixes between them: not two fixes of one movement
// (a truck driving 90 s at that speed covers far more), so no drive and no live drive shown.
func TestDriftSpikesAcrossStillFixesOpenNothing(t *testing.T) {
	ev := append(parkedInGo(), evFix(100, 9, 0))
	for tt := 103.0; tt < 190; tt += 3 {
		ev = append(ev, evFix(tt, 0, float64(int(tt)%3)))
	}
	ev = append(ev, evFix(190, 9, 60))
	for tt := 205.0; tt < 800; tt += 15 {
		ev = append(ev, evOdo(tt, 0))
	}
	r := hookedRun("R2")
	active := 0.0
	for _, e := range ev {
		r.run(t, []corpusEvent{e})
		if r.m.ActiveDrive(replayVehicle) != nil {
			active = e.T
		}
	}
	s := r.m.sessions[replayVehicle]
	t.Logf("driveCounter=%d hooks=%d open=%v lastActiveAt=%v", s.driveCounter, drivesHooked(r.m), s.drive != nil, active)
	if s.driveCounter != 0 {
		t.Errorf("want no drive, got %d (active drive shown until t=%v)", s.driveCounter, active)
	}
}

// runSkewed plays events, sending every gnss fix with its fix time skewed by skew from the server clock.
func runSkewed(t *testing.T, r *replayRun, events []corpusEvent, skew time.Duration) {
	t.Helper()
	for _, e := range events {
		if e.Kind != "fix" {
			r.run(t, []corpusEvent{e})
			continue
		}
		r.clock = r.at(e.T)
		r.m.applyDynamicsGNSS(context.Background(), replayVehicle, &DynamicsGNSS{Latitude: *e.Along / 111320, Longitude: 1,
			SpeedMS: *e.MPH / kphToMi / 3.6, TimestampMs: r.clock.Add(skew).UnixMilli()})
	}
}

var fixClockSkews = []time.Duration{-10 * time.Minute, -3 * time.Minute, -30 * time.Second, 0, 30 * time.Second, 3 * time.Minute, 10 * time.Minute}

func TestSkewedFixClockGearlessDriveOpens(t *testing.T) {
	for _, skew := range fixClockSkews {
		t.Run(fmt.Sprint(skew), func(t *testing.T) {
			events, miles, _, _ := gearlessCorpus(17, 1.5)
			r := gearlessRun("R2")
			runSkewed(t, r, events, skew)
			s := r.m.sessions[replayVehicle]
			dist := 0.0
			if lc := s.lastClosed; lc != nil {
				dist = r.m.liveDriveRow(replayVehicle, lc).DistanceMi
			}
			t.Logf("skew %v: drives=%d open=%v dist=%.2f miles=%.2f", skew, s.driveCounter, s.drive != nil, dist, miles)
			if s.driveCounter != 1 {
				t.Errorf("skew %v: want 1 drive, got %d", skew, s.driveCounter)
			}
		})
	}
}

// As TestFixesAcrossAParkOpenNothing / TestLateOdometerNoFixAfterParallaxParkOpensNothing, fixes skewed.
func TestSkewedFixClockParkVetoes(t *testing.T) {
	for _, skew := range fixClockSkews {
		for _, tc := range []struct {
			name  string
			after []corpusEvent
			odo   float64
		}{
			{"fix after park", []corpusEvent{evFix(80, 10, 400)}, 2 * kmToMi},
			{"late odo after park", []corpusEvent{evOdo(80, 3*kmToMi)}, 3 * kmToMi},
		} {
			t.Run(fmt.Sprint(tc.name, "/", skew), func(t *testing.T) {
				ev := []corpusEvent{
					{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60},
					evPx(10, rvmPowerState, pxPowerGo, 10),
					evPx(20, rvmDriveGear, pxD, 20),
					evFix(27, 20, 0), evOdo(27, 0),
					evFix(34, 30, 90), evOdo(34, kmToMi),
					evFix(41, 12, 180), evOdo(41, 2*kmToMi),
					evPx(45, rvmDriveGear, pxP, 45),
				}
				ev = append(ev, tc.after...)
				for tt := 95.0; tt < 600; tt += 15 {
					ev = append(ev, evOdo(tt, tc.odo))
				}
				ev = append(ev, evPx(610, rvmPowerState, pxReady, 610), evOdo(620, tc.odo))
				r := hookedRun("R2")
				runSkewed(t, r, ev, skew)
				s := r.m.sessions[replayVehicle]
				if s.driveCounter != 1 || drivesHooked(r.m) != 1 {
					t.Errorf("want 1 drive and 1 hook, got %d drives, %d hooks", s.driveCounter, drivesHooked(r.m))
				}
			})
		}
	}
}

// N4 (gearless close by leaving go, back to go, late km step) with skewed fixes.
func TestSkewedFixClockLateOdometerAfterLeavingGo(t *testing.T) {
	for _, skew := range fixClockSkews {
		t.Run(fmt.Sprint(skew), func(t *testing.T) {
			events, _, _, _ := gearlessCorpus(4, 0)
			var cut []corpusEvent
			var lastT, lastOdo float64
			for _, e := range events {
				if e.Kind == "fix" && *e.MPH == 3 {
					break
				}
				cut = append(cut, e)
				lastT = e.T
				if e.Odo != nil {
					lastOdo = *e.Odo
				}
			}
			r := hookedRun("R2")
			runSkewed(t, r, cut, skew)
			r.run(t, []corpusEvent{evPx(lastT+10, rvmPowerState, pxReady, lastT+10)})
			r.run(t, []corpusEvent{evPx(lastT+40, rvmPowerState, pxPowerGo, lastT+40), evOdo(lastT+50, lastOdo+kmToMi)})
			for tt := lastT + 57; tt < lastT+660; tt += 7 {
				r.run(t, []corpusEvent{evOdo(tt, lastOdo+kmToMi)})
			}
			r.run(t, []corpusEvent{evPx(lastT+700, rvmPowerState, pxReady, lastT+700)})
			s := r.m.sessions[replayVehicle]
			if s.driveCounter != 1 {
				t.Errorf("want 1 drive, got %d", s.driveCounter)
			}
		})
	}
}

// A gearless drive closed by plugging in (which sets no lastClosed), unplugged in go after a short charge, then a late odometer step
// within 2 min of the last fix at speed: no second drive.
func TestLateOdometerAfterShortChargeInGoOpensNothing(t *testing.T) {
	for _, chargeS := range []float64{20, 40, 60} {
		events, _, _, _ := gearlessCorpus(4, 0)
		var cut []corpusEvent
		var lastT, lastOdo float64
		for _, e := range events {
			if e.Kind == "fix" && *e.MPH == 3 {
				break
			}
			cut = append(cut, e)
			lastT = e.T
			if e.Odo != nil {
				lastOdo = *e.Odo
			}
		}
		r := hookedRun("R2")
		r.run(t, cut)
		r.run(t, []corpusEvent{
			{T: lastT + 10, Kind: "vs", MPH: ptrF(0), CS: "charging_active", Status: "chrgr_sts_connected_charging", KW: ptrF(7), SoC: 61},
			{T: lastT + 10 + chargeS, Kind: "vs", CS: "sna", Status: "chrgr_sts_not_connected", KW: ptrF(0), SoC: 61},
			evOdo(lastT+15+chargeS, lastOdo+kmToMi),
		})
		for tt := lastT + 25 + chargeS; tt < lastT+700; tt += 7 {
			r.run(t, []corpusEvent{evOdo(tt, lastOdo+kmToMi)})
		}
		r.run(t, []corpusEvent{evPx(lastT+710, rvmPowerState, pxReady, lastT+710)})
		s := r.m.sessions[replayVehicle]
		t.Logf("charge %vs: drives=%d hooks=%d open=%v lastT=%v", chargeS, s.driveCounter, drivesHooked(r.m), s.drive != nil, lastT)
		if lc := s.lastClosed; lc != nil {
			row := r.m.liveDriveRow(replayVehicle, lc)
			t.Logf("  lastClosed start=%v end=%v dist=%.2f gearless=%v", row.StartedAt.Sub(corpusEpoch).Seconds(), row.EndedAt.Sub(corpusEpoch).Seconds(), row.DistanceMi, lc.gearless)
		}
		if s.driveCounter != 1 {
			t.Errorf("charge %vs: want 1 drive, got %d (hooks %d)", chargeS, s.driveCounter, drivesHooked(r.m))
		}
	}
}

// A gearless drive closed on leaving go while moving, back to go 30 s later and a fix at speed 300 m on: the fix before the close and
// this one are one movement, so the drive resumes (one drive), with or without a late odometer step.
func TestLeavingGoAndBackWhileMovingResumes(t *testing.T) {
	for _, lateStep := range []bool{false, true} {
		events, _, _, _ := gearlessCorpus(4, 0)
		var cut []corpusEvent
		var lastT, lastOdo, lastAlong float64
		for _, e := range events {
			if e.Kind == "fix" && *e.MPH == 3 {
				break
			}
			cut = append(cut, e)
			lastT = e.T
			if e.Odo != nil {
				lastOdo = *e.Odo
			}
			if e.Kind == "fix" {
				lastAlong = *e.Along
			}
		}
		r := hookedRun("R2")
		r.run(t, cut)
		r.run(t, []corpusEvent{evPx(lastT+10, rvmPowerState, pxReady, lastT+10), evPx(lastT+40, rvmPowerState, pxPowerGo, lastT+40),
			evFix(lastT+50, 20, lastAlong+300)})
		s := r.m.sessions[replayVehicle]
		openAfterFix := s.drive != nil
		if lateStep {
			r.run(t, []corpusEvent{evOdo(lastT+60, lastOdo+kmToMi)})
		}
		for tt := lastT + 67; tt < lastT+700; tt += 7 {
			r.run(t, []corpusEvent{evOdo(tt, lastOdo+map[bool]float64{false: 0, true: kmToMi}[lateStep])})
		}
		r.run(t, []corpusEvent{evPx(lastT+710, rvmPowerState, pxReady, lastT+710)})
		if !openAfterFix || s.driveCounter != 1 {
			t.Errorf("lateStep=%v: open after the fix %v, drives %d; want the drive resumed (one drive)", lateStep, openAfterFix, s.driveCounter)
		}
	}
}

// As TestParkVetoWithoutAClosedDrive "fix after the park", the fix 150 m on (needs max(50, 0.5*10 mph*39 s) = 87 m).
func TestFixFarAfterParkNoClosedDriveOpensNothing(t *testing.T) {
	ev := append(parkedInGo(), evFix(41, 12, 200), evOdo(42, 0), evPx(45, rvmDriveGear, pxP, 45), evFix(80, 10, 350))
	for tt := 95.0; tt < 400; tt += 15 {
		ev = append(ev, evOdo(tt, 0))
	}
	r := hookedRun("R2")
	r.run(t, ev)
	if s := r.m.sessions[replayVehicle]; s.driveCounter != 0 {
		t.Errorf("want no drive, got %d", s.driveCounter)
	}
}

// As TestFixesAcrossAParkOpenNothing, the fix after the park 220 m on from the 12 mph fix (needs max(50, 0.5*10 mph*39 s) = 87 m).
func TestFixesFarAcrossAParkOpenNothing(t *testing.T) {
	ev := []corpusEvent{
		{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60},
		evPx(10, rvmPowerState, pxPowerGo, 10),
		evPx(20, rvmDriveGear, pxD, 20),
		evFix(27, 20, 0), evOdo(27, 0),
		evFix(34, 30, 90), evOdo(34, kmToMi),
		evFix(41, 12, 180), evOdo(41, 2*kmToMi),
		evPx(45, rvmDriveGear, pxP, 45),
		evFix(80, 10, 400),
	}
	for tt := 95.0; tt < 600; tt += 15 {
		ev = append(ev, evOdo(tt, 2*kmToMi))
	}
	ev = append(ev, evPx(610, rvmPowerState, pxReady, 610), evOdo(620, 2*kmToMi))
	r := hookedRun("R2")
	r.run(t, ev)
	s := r.m.sessions[replayVehicle]
	if s.driveCounter != 1 || drivesHooked(r.m) != 1 {
		t.Errorf("want 1 drive and 1 hook, got %d drives, %d hooks", s.driveCounter, drivesHooked(r.m))
	}
}

// The odometer open needs a fix at speed in the last motionPrevMaxAge: a step long after the only fix opens nothing.
func TestLateOdometerLongAfterFixOpensNothing(t *testing.T) {
	ev := append(parkedInGo(), evFix(100, 12, 0), evOdo(101, 0))
	for tt := 115.0; tt < 400; tt += 15 {
		ev = append(ev, evOdo(tt, 0))
	}
	ev = append(ev, evOdo(400, kmToMi), evOdo(415, kmToMi))
	r := hookedRun("R2")
	r.run(t, ev)
	if s := r.m.sessions[replayVehicle]; s.driveCounter != 0 {
		t.Errorf("want no drive, got %d", s.driveCounter)
	}
}

// Two fixes at speed more than motionPrevMaxAge apart are not one movement, however far apart they lie.
func TestFixesTooFarApartInTimeOpenNothing(t *testing.T) {
	ev := append(parkedInGo(), evFix(100, 9, 0), evOdo(101, 0), evFix(280, 9, 900), evOdo(281, 0), evOdo(300, 0))
	r := hookedRun("R2")
	r.run(t, ev)
	if s := r.m.sessions[replayVehicle]; s.driveCounter != 0 {
		t.Errorf("want no drive, got %d", s.driveCounter)
	}
}
