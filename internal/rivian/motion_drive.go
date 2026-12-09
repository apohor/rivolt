package rivian

import (
	"math"
	"strings"
	"time"
)

// Gearless drives (Dec 2026). An R2 gets its gear only from Parallax (dynamics.vehicle.gear), and in Dec 2026 the cloud sent no gear
// frame for a whole drive: the truck was in power state go, its speed reached highway speed and its odometer rose, while the
// cached gear stayed at the P of the last park hours before, so no drive was opened. The subscription itself was healthy. The
// recorder now also reads motion as driving, on its lifecycle view only (the sample rows and the cache keep what the truck said):
//
//   - movement is an odometer rise or a new GPS fix (its fix time or position changed) whose own speed is over driveCloseSpeedMph. The
//     cached speed is not that: frames without a fix repeat it, and a push's speed 0 is dropped by the merge, so a stopped truck's
//     fresh vehicleState fix would carry its last moving speed.
//   - open: no drive is open, the gear does not read driving, the power state is go, not plugged in and charging, and either the
//     odometer rose since the last recorded reading with a fix at speed in the last motionPrevMaxAge, or two fixes at speed (at most
//     motionPrevMaxAge apart) read motionOpenSpeedMph or more and lie motionOpenMinM or more apart, and at least motionOpenTrackShare
//     of what their speeds would cover between them. A GPS speed can jump on a parked truck; the odometer does not move. A park reported after the fix at speed vetoes it (a fresh Parallax P, or the gear turning P
//     on a frame), so a drive just parked is not resumed by its last speed and a late odometer step after a park opens nothing.
//   - hold: a drive opened (or last continued) this way stays open while the power state is go, no fresh Parallax P arrived after it
//     opened, and the truck moved within motionIdleClose: a red light or a queue doesn't end it, as a gear D would not.
//   - close: power state leaving go, a fresh Parallax P, or motionIdleClose without movement; the drive ends at its last moving frame.
//     A gearless drive whose odometer never rose writes no row and fires no close hook.
//
// A drive opened by a reported driving gear is not touched (its P is real: R1 vehicleState, a fresh Parallax P), and a driving gear
// arriving mid-drive turns a gearless drive into a normal one. There is one accumulator either way, so the gear path and the motion
// path can't both count a trip. The drive's state lives on the drive (gearless, lastMovedAt) and in its snapshot, so any replica that
// takes the truck over continues it the same way; the open-side readings (last odometer, last fix, last park) are per frame and fill again
// from the next frames after a takeover.
const (
	// motionIdleClose is how long a gearless drive may stand still in power state go before it is closed as parked: longer than a
	// red light or a drive-through queue, short of a stop where the driver stays in the truck.
	motionIdleClose = 5 * time.Minute
	// motionOpenSpeedMph is the speed two frames in a row must read to open a drive without the odometer rising: well above the
	// speed a GPS fix wanders at on a parked truck. A slower start waits for the odometer.
	motionOpenSpeedMph = 6.0
	// motionOpenMinM is how far apart two fixes must lie to open a drive without the odometer rising: past the metres a parked
	// truck's fix wanders.
	motionOpenMinM = 50.0
	// motionOpenTrackShare is the share of the distance the two fixes' speeds would cover between them that must lie between them: two
	// drift spikes far apart in time on a parked truck lie metres apart, a truck driving them lies most of that way.
	motionOpenTrackShare = 0.5
	mphToMS              = 0.44704
	// motionPrevMaxAge is how far apart two fixes (or two odometer readings) may be to count as one movement.
	motionPrevMaxAge = 2 * time.Minute
	// motionPxParkFresh is how recent a Parallax P must be to veto opening a drive on motion.
	motionPxParkFresh = 30 * time.Second
)

func isPowerGo(ps string) bool { return strings.EqualFold(strings.TrimSpace(ps), "go") }

// fixTime is when curr's position was measured: its fix time, else its frame time.
func fixTime(st *State) time.Time {
	if !st.LocationFixAt.IsZero() {
		return st.LocationFixAt
	}
	return st.At
}

// freshFix reports whether curr carries a GPS fix prev did not: a newer fix time, or (with no fix times) a new position.
func freshFix(curr, prev *State) bool {
	if curr.Latitude == 0 && curr.Longitude == 0 {
		return false
	}
	if prev == nil {
		return true
	}
	if !curr.LocationFixAt.IsZero() && !prev.LocationFixAt.IsZero() {
		return curr.LocationFixAt.After(prev.LocationFixAt)
	}
	return curr.Latitude != prev.Latitude || curr.Longitude != prev.Longitude
}

// motionFix is one GPS fix with the speed measured with it.
type motionFix struct {
	at       time.Time // fix time (the truck's clock)
	seen     time.Time // when the frame carrying it was recorded (this server's clock, as park and close times are)
	lat, lon float64
	mph      float64
}

// ownFixOf returns curr's fix when curr carries a new one with its own speed (see State.ownFix), else nil.
func ownFixOf(curr, prev *State) *motionFix {
	if !curr.ownFix || !freshFix(curr, prev) {
		return nil
	}
	return &motionFix{at: fixTime(curr), seen: curr.At, lat: curr.Latitude, lon: curr.Longitude, mph: curr.ownFixKph * kphToMi}
}

// noteMotionReadings keeps the open-side readings current for every recorded frame: the last odometer reading and when it was seen,
// the last fix whose own speed was over driveCloseSpeedMph (a push with a fix but no speed reads 0 and must not hide it), and the time
// the gear last turned P on a frame. Must be called with m.sessMu held.
func (s *liveSessions) noteMotionReadings(curr, prev *State, fix *motionFix) {
	if curr == nil {
		return
	}
	if curr.OdometerKm > 0 {
		s.motionOdoKm, s.motionOdoAt = curr.OdometerKm, curr.At
	}
	if fix != nil && fix.mph > driveCloseSpeedMph {
		s.motionFix = fix
	}
	if prev != nil && isDrivingGear(prev.Gear) && strings.EqualFold(strings.TrimSpace(curr.Gear), "P") {
		s.motionParkAt = curr.At
	}
}

// motionView returns curr with a driving gear when the truck is moving in power state go while its gear reads park or nothing (see
// above), else curr itself. prev is the cached state before this frame (nil when none).
//
// Must be called with m.sessMu held.
func (s *liveSessions) motionView(curr, prev *State, m *StateMonitor) *State {
	if curr == nil {
		return curr
	}
	odoBeforeKm, odoBeforeAt, fixBefore := s.motionOdoKm, s.motionOdoAt, s.motionFix
	fix := ownFixOf(curr, prev)
	s.noteMotionReadings(curr, prev, fix)
	if isDrivingGear(curr.Gear) || !isPowerGo(curr.PowerState) {
		return curr
	}
	fixMoving := fix != nil && fix.mph > driveCloseSpeedMph
	charging := isChargingCS(curr.ChargerState) && s.plugged(curr)
	pxGear, pxAt := m.lastParallaxGear(curr.VehicleID)
	if d := s.drive; d != nil {
		if !d.gearless {
			return curr
		}
		if pxGear == "P" && !pxAt.IsZero() && pxAt.After(d.startedAt) {
			return curr // the truck reported a park after the drive opened
		}
		odoMi := curr.OdometerKm * kmToMi
		odoRose := odoMi > 0 && d.endOdoMi > 0 && odoMi > d.endOdoMi
		if charging && !odoRose {
			return curr
		}
		moved := fixMoving || odoRose
		if !moved && (d.lastMovedAt.IsZero() || curr.At.Sub(d.lastMovedAt) >= motionIdleClose) {
			return curr
		}
		view := *curr
		view.Gear = "D"
		view.motion, view.motionMoved = true, moved
		return &view
	}
	if charging {
		return curr
	}
	// A park reported after the fix that shows the truck moving: that speed is the drive's that just ended.
	parkAt := s.motionParkAt
	if pxGear == "P" && pxAt.After(parkAt) {
		parkAt = pxAt
	}
	if pxGear == "P" && !pxAt.IsZero() && m.since(pxAt) < motionPxParkFresh {
		return curr
	}
	// The latest fix at speed: newer than any park and than the end of the last drive closed (a gearless drive closed by leaving go or
	// by plugging in reports no park), and recent. The fix before it may predate that end: a truck that left go and came back while
	// moving resumes its drive.
	latest := s.motionFix
	if latest == nil || (!parkAt.IsZero() && !latest.seen.After(parkAt)) ||
		(!s.motionDriveEndAt.IsZero() && !latest.seen.After(s.motionDriveEndAt)) || curr.At.Sub(latest.seen) > motionPrevMaxAge {
		return curr
	}
	var startOdoKm float64
	odoRose := odoBeforeKm > 0 && curr.OdometerKm > odoBeforeKm && curr.At.Sub(odoBeforeAt) <= motionPrevMaxAge
	switch {
	case odoRose:
		startOdoKm = odoBeforeKm
	case !fixMoving || fixBefore == nil:
		return curr
	default:
		// Two fixes in a row at speed, far enough apart that it is not a parked truck's fix wandering.
		age := fix.at.Sub(fixBefore.at)
		if age <= 0 || age > motionPrevMaxAge || fix.mph < motionOpenSpeedMph || fixBefore.mph < motionOpenSpeedMph ||
			(!parkAt.IsZero() && !fixBefore.seen.After(parkAt)) ||
			haversineM(fixBefore.lat, fixBefore.lon, fix.lat, fix.lon) < math.Max(motionOpenMinM, motionOpenTrackShare*math.Min(fix.mph, fixBefore.mph)*mphToMS*age.Seconds()) {
			return curr
		}
		if odoBeforeKm > 0 && odoBeforeKm <= curr.OdometerKm {
			startOdoKm = odoBeforeKm
		}
	}
	view := *curr
	view.Gear = "D"
	view.motion, view.motionMoved = true, true
	view.motionStartOdoKm = startOdoKm
	return &view
}

// noteMotion keeps a drive's gearless state and last movement current for one driving frame.
func (d *liveDrive) noteMotion(curr *State) {
	d.gearless = curr.motion
	if (!curr.motion || curr.motionMoved || d.lastMovedAt.IsZero()) && curr.At.After(d.lastMovedAt) {
		d.lastMovedAt = curr.At
	}
}

// motionPhantom reports a gearless drive whose odometer never rose: motion the odometer did not confirm, so no row and no close hook.
func (d *liveDrive) motionPhantom() bool {
	return d != nil && d.gearless && !(d.startOdoMi > 0 && d.endOdoMi > d.startOdoMi)
}

// trimIdleTail ends a gearless drive at its last moving frame: the minutes it stood still in power state go before it closed were not
// driving. A drive opened by a reported gear keeps its end.
func (d *liveDrive) trimIdleTail() {
	if d.gearless && !d.lastMovedAt.Before(d.startedAt) && d.endAt.After(d.lastMovedAt) {
		d.endAt = d.lastMovedAt
	}
}

// gearlessDriveOpen reports whether the vehicle has a gearless drive open on this monitor: a power state change then has to reach the
// lifecycle, because it is what closes that drive.
func (m *StateMonitor) gearlessDriveOpen(vehicleID string) bool {
	m.sessMu.Lock()
	defer m.sessMu.Unlock()
	s := m.sessions[vehicleID]
	return s != nil && s.drive != nil && s.drive.gearless
}
