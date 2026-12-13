package rivian

import "time"

// A no-motion ghost is a drive that opened on a gear alone and closed within seconds having moved nothing: the driver shifted P to D (or R) and
// back, or a stale gear rode in on a stall gap or a takeover. It is not a trip, so it is never persisted; it is counted instead
// (rivolt_session_ghost_total{kind="drive",reason}), so the counter says how often each cause happens.
//
// The bounds are ghostMaxDuration and ghostMaxMiles (rollout_obs.go), the same shape #2856 measures on stored rows. A drive that sits in gear
// longer than ghostMaxDuration, or whose speed or odometer moves at all, is written as before: the row appears the moment it stops looking
// like a ghost, with its original start.
const (
	// GhostShiftNoMotion: the vehicle was reporting normally and the gear went P, D or R, P within seconds with nothing moving.
	GhostShiftNoMotion = "shift_no_motion"
	// GhostStallGap: the frame that opened the drive came after a silence of more than ghostStallGap (the vehicleState stream had stalled).
	GhostStallGap = "stall_gap"
	// GhostTakeover: the drive opened inside the takeover window of this pod's ownership (takeoverWindow).
	GhostTakeover = "takeover"
	// ghostStallGap: a longer silence than this before the opening frame is a stall, not a shift the pod watched happen.
	ghostStallGap = 30 * time.Second
)

// noMotionGhost reports whether the drive, as it stands, is a no-motion ghost. A gearless (motion-opened) drive, a drive continued from its
// stored row, and one that ever showed speed or an odometer rise are never one.
func (d *liveDrive) noMotionGhost() bool {
	return d != nil && !d.gearless && !d.resumedFromDB && !d.moved && d.maxSpeed == 0 &&
		d.endAt.Sub(d.startedAt) <= ghostMaxDuration && d.endOdoMi-d.startOdoMi < ghostMaxMiles
}

// phantom reports a drive that never reached the store and must fire no close hook.
func (d *liveDrive) phantom() bool {
	return d.motionPhantom() || d.noMotionGhost() ||
		(!d.endAt.After(d.startedAt) && d.endSoC == d.startSoC && d.endOdoMi == d.startOdoMi)
}

// ghostReasonAtOpen says why a drive that opened on this frame would be a ghost. Called under sessMu with the frame that opens it.
func (m *StateMonitor) ghostReasonAtOpen(s *liveSessions, curr, prev *State) string {
	if s.takeover != nil && m.clock().Sub(s.takeover.at) <= takeoverWindow {
		return GhostTakeover
	}
	if prev != nil && !prev.At.IsZero() && curr.At.Sub(prev.At) > ghostStallGap {
		return GhostStallGap
	}
	return GhostShiftNoMotion
}

// noteGhostDrive counts a ghost once, when its closing write is skipped. A drive still open is not counted: it may yet move.
func (m *StateMonitor) noteGhostDrive(d *liveDrive) {
	if !d.final || d.ghostCount {
		return
	}
	d.ghostCount = true
	reason := d.ghostReason
	if reason == "" {
		reason = GhostShiftNoMotion
	}
	if d.ghostFlag != nil {
		d.ghostFlag.Store(true) // classifyFresh reads the flag: counted here, so not a split
	}
	m.noteRollout(RolloutGhost, KindDrive, reason)
}
