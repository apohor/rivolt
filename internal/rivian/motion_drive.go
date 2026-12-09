package rivian

import (
	"strings"
	"time"
)

// Gearless drives (Dec 2026). An R2 gets its gear only from Parallax (dynamics.vehicle.gear), and in Dec 2026 the cloud sent no gear
// frame for a whole drive: the truck was in power state go, its speed reached highway speed and its odometer rose, while the
// cached gear stayed at the P of the last park hours before, so no drive was opened. The subscription itself was healthy. The
// recorder now also reads motion as driving, on its lifecycle view only (the sample rows and the cache keep what the truck said):
//
//   - open: no drive is open, the gear does not read driving, the power state is go, the speed is over driveCloseSpeedMph, and
//     either the odometer rose since the frame before or this frame and the one before both read motionOpenSpeedMph or more (the
//     frame before at most motionPrevMaxAge old). A GPS speed can jump on a parked truck; the odometer does not move. A fresh
//     Parallax P (under 30 s old) vetoes it, and a truck plugged in and charging needs the odometer to rise, so a stale speed can't
//     close a charge.
//   - hold: a drive opened (or last continued) this way stays open while the power state is go, no fresh Parallax P arrived after
//     it opened, and the truck moved within motionIdleClose: a red light or a queue doesn't end it, as a gear D would not.
//   - close: power state leaving go, a fresh Parallax P, or motionIdleClose standing still; the drive ends at its last moving frame.
//
// A drive opened by a reported driving gear is not touched (its P is real: R1 vehicleState, a fresh Parallax P), and a driving gear
// arriving mid-drive turns a gearless drive into a normal one. There is one accumulator either way, so the gear path and the motion
// path can't both count a trip. The state lives on the drive (gearless, lastMovedAt) and in its snapshot, so any replica that takes
// the truck over continues it the same way.
const (
	// motionIdleClose is how long a gearless drive may stand still in power state go before it is closed as parked: longer than a
	// red light or a drive-through queue, short of a stop where the driver stays in the truck.
	motionIdleClose = 5 * time.Minute
	// motionOpenSpeedMph is the speed two frames in a row must read to open a drive without the odometer rising: well above the
	// speed a GPS fix wanders at on a parked truck. A slower start waits for the odometer.
	motionOpenSpeedMph = 6.0
	// motionPrevMaxAge is how old the frame before may be for the two to count as one movement.
	motionPrevMaxAge = 2 * time.Minute
	// motionPxParkFresh is how recent a Parallax P must be to veto opening a drive on motion.
	motionPxParkFresh = 30 * time.Second
)

func isPowerGo(ps string) bool { return strings.EqualFold(strings.TrimSpace(ps), "go") }

// motionView returns curr with a driving gear when the truck is moving in power state go while its gear reads park or nothing (see
// above), else curr itself. prev is the cached state before this frame (nil when none).
//
// Must be called with m.sessMu held.
func (s *liveSessions) motionView(curr, prev *State, m *StateMonitor) *State {
	if curr == nil || isDrivingGear(curr.Gear) || !isPowerGo(curr.PowerState) {
		return curr
	}
	mph := curr.SpeedKph * kphToMi
	odoMi := curr.OdometerKm * kmToMi
	charging := isChargingCS(curr.ChargerState) && s.plugged(curr)
	pxGear, pxAt := m.lastParallaxGear(curr.VehicleID)
	var startOdoKm float64
	if d := s.drive; d != nil {
		if !d.gearless {
			return curr
		}
		if pxGear == "P" && !pxAt.IsZero() && pxAt.After(d.startedAt) {
			return curr // the truck reported a park after the drive opened
		}
		odoRose := odoMi > 0 && d.endOdoMi > 0 && odoMi > d.endOdoMi
		if charging && !odoRose {
			return curr
		}
		moved := mph > driveCloseSpeedMph || odoRose
		if !moved && (d.lastMovedAt.IsZero() || curr.At.Sub(d.lastMovedAt) >= motionIdleClose) {
			return curr
		}
	} else {
		if mph <= driveCloseSpeedMph || prev == nil {
			return curr
		}
		if pxGear == "P" && !pxAt.IsZero() && m.since(pxAt) < motionPxParkFresh {
			return curr
		}
		age := curr.At.Sub(prev.At)
		if age < 0 || age > motionPrevMaxAge {
			return curr
		}
		odoRose := prev.OdometerKm > 0 && curr.OdometerKm > prev.OdometerKm
		if charging && !odoRose {
			return curr
		}
		if !odoRose && (mph < motionOpenSpeedMph || prev.SpeedKph*kphToMi < motionOpenSpeedMph) {
			return curr
		}
		if prev.OdometerKm > 0 && prev.OdometerKm <= curr.OdometerKm {
			startOdoKm = prev.OdometerKm
		}
	}
	view := *curr
	view.Gear = "D"
	view.motion = true
	view.motionStartOdoKm = startOdoKm
	return &view
}

// noteMotion keeps a drive's gearless state and last movement current for one driving frame. odoBefore is the drive's end odometer
// before this frame was folded in.
func (d *liveDrive) noteMotion(curr *State, odoBefore float64) {
	d.gearless = curr.motion
	odoMi := curr.OdometerKm * kmToMi
	if curr.SpeedKph*kphToMi > driveCloseSpeedMph || (odoMi > 0 && odoBefore > 0 && odoMi > odoBefore) || d.lastMovedAt.IsZero() {
		if curr.At.After(d.lastMovedAt) {
			d.lastMovedAt = curr.At
		}
	}
}

// trimIdleTail ends a gearless drive at its last moving frame: the minutes it stood still in power state go before it closed were not
// driving. A drive opened by a reported gear keeps its end.
func (d *liveDrive) trimIdleTail() {
	if d.gearless && d.lastMovedAt.After(d.startedAt) && d.endAt.After(d.lastMovedAt) {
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
