package rivian

import (
	"context"
	"math"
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

// gearlessCorpus is a generated R2 drive with no gear frame at all (the Dec 2026 shape): parked in P since t=1, woken to go at 60,
// then frames every 7 s from t=100 with the speed rising to cruise and the odometer moving in whole-kilometre steps, as an R2's does.
// A red light of stopMin minutes (speed 0, still in go) sits half way. Every 180 s the cloud replays the old P and the go (a
// resubscribe). The truck stops at the end and leaves go (ready, then standby, then sleep). It returns the events, the miles the
// odometer rose, and the offsets of the first and last moving frames.
func gearlessCorpus(km int, stopMin float64) (ev []corpusEvent, miles, firstMove, lastMove float64) {
	ev = []corpusEvent{
		{T: 0, Kind: "vs", MPH: ptrF(0), Odo: ptrF(0), CS: "sna", Status: "chrgr_sts_not_connected", SoC: 60},
		evPx(1, rvmDriveGear, pxP, 1),
		evPx(30, rvmPowerState, pxReady, 30),
		evPx(60, rvmPowerState, pxPowerGo, 60),
	}
	t, distKm, step := 100.0, 0.0, 0
	stopAt := float64(km) / 2
	stopped := false
	nextReplay := 280.0
	for int(distKm) < km {
		mph := math.Min(5+float64(step)*3, 40)
		if !stopped && distKm >= stopAt {
			// Brake to a stop, wait, go on.
			for _, s := range []float64{20, 8, 0} {
				ev = append(ev, evVS(t, s, float64(int(distKm))*kmToMi))
				t += 7
			}
			for w := 0.0; w < stopMin*60; w += 7 {
				ev = append(ev, evVS(t, 0, float64(int(distKm))*kmToMi))
				t += 7
			}
			stopped, step = true, 0
			mph = 5
		}
		if firstMove == 0 {
			firstMove = t
		}
		lastMove = t
		ev = append(ev, evVS(t, mph, float64(int(distKm))*kmToMi))
		distKm += mph / kphToMi * 7 / 3600
		t += 7
		step++
		if t >= nextReplay {
			ev = append(ev, evPx(t, rvmDriveGear, pxP, 1), evPx(t, rvmPowerState, pxPowerGo, 60))
			nextReplay += 180
		}
	}
	miles = float64(km) * kmToMi
	ev = append(ev, evVS(t, 3, miles))
	lastMove = t
	ev = append(ev, evVS(t+7, 0, miles), evVS(t+14, 0, miles))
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
	if s := off(d.StartedAt); s < firstMove || s > firstMove+7 {
		t.Errorf("started at t=%v, want the first moving frame (%v)", s, firstMove)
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
		if e.Kind == "vs" && e.MPH != nil && *e.MPH == 3 {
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
		evVS(lastT+7, 30, lastOdo+kmToMi),
		evVS(lastT+14, 0, lastOdo+kmToMi),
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

// A parked truck in go whose GPS speed wanders, frame by frame as the gnss feed delivers it (each frame's prev is the one before):
// single jumps, and pairs under motionOpenSpeedMph, with the odometer still. No drive.
func TestGPSDriftInGoOpensNothing(t *testing.T) {
	m := NewStateMonitor(nil, nil)
	ctx := context.Background()
	t0 := time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)
	var prev *State
	for i, mph := range []float64{0, 1.5, 9, 0, 4, 5, 2.5, 12, 0.5, 3, 0, 15, 1, 5.5, 5.9, 0} {
		f := &State{VehicleID: "v", At: t0.Add(time.Duration(i*7) * time.Second), Gear: "P", PowerState: "go", SpeedKph: mph / kphToMi, OdometerKm: 100}
		m.recordFrame(ctx, "v", prev, f, true)
		prev = f
	}
	if s := m.sessions["v"]; s.drive != nil || s.driveCounter != 0 {
		t.Fatalf("GPS drift opened a drive (counter %d)", s.driveCounter)
	}
}

// R1: vehicleState gives the gear, and a P while the truck is still in go ends the drive as before (a gear drive is never held).
func TestR1ParkInGoClosesAsBefore(t *testing.T) {
	m := NewStateMonitor(nil, nil)
	ctx := context.Background()
	t0 := time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)
	frame := func(sec int, gear string, mph, km float64) *State {
		return &State{VehicleID: "v", At: t0.Add(time.Duration(sec) * time.Second), Gear: gear, PowerState: "go", SpeedKph: mph / kphToMi, OdometerKm: km}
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
