package rivian

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// AccessRefusedObserver is optionally implemented by the SleepObserver (main's metrics adapter): told +1 when a vehicle on this pod enters the
// refused state and -1 when it leaves it (a frame arrived, or the pod stopped owning it). The sum over pods is the vehicles refused now.
type AccessRefusedObserver interface {
	OnAccessRefused(delta int)
}

func (m *StateMonitor) accessObserver() AccessRefusedObserver {
	m.mu.RLock()
	obs := m.sleepObserver
	m.mu.RUnlock()
	o, _ := obs.(AccessRefusedObserver)
	return o
}

// AccessMarker records a vehicle's refused state where the alert rules can read it (the lease row in Postgres). MarkAccessRefused(true) is
// called on every publish tick while the refusal stands, (false) once when it ends. Optional: nil means nothing is recorded.
type AccessMarker interface {
	MarkAccessRefused(ctx context.Context, vehicleID string, refused bool) error
}

// SetAccessMarker wires the marker. Call it before the monitor starts.
func (m *StateMonitor) SetAccessMarker(am AccessMarker) {
	m.mu.Lock()
	m.accessMarker = am
	m.mu.Unlock()
}

// accessMarkEvery is how often a refused vehicle's lease-row stamp is renewed.
const accessMarkEvery = time.Minute

func (m *StateMonitor) markAccess(vehicleID string, refused bool) {
	m.mu.RLock()
	am := m.accessMarker
	m.mu.RUnlock()
	if am == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := am.MarkAccessRefused(ctx, vehicleID, refused); err != nil {
		m.logger.Debug("access refused mark failed", "vehicle", logVehicle(vehicleID), "err", err.Error())
	}
}

func (m *StateMonitor) accessStore() AccessStore {
	if m.liveStateStore == nil {
		return nil
	}
	as, _ := m.liveStateStore.(AccessStore)
	return as
}

// logVehicle is the short form of a vehicle id for log lines: its first 8 characters.
func logVehicle(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// onAccessChange is the client's report that a vehicle entered (refused) or left the refused state: log it, count it, and publish it where
// every replica can read it.
func (m *StateMonitor) onAccessChange(vehicleID string, refused bool) {
	delta := -1
	if refused {
		delta = 1
		m.logger.Warn("rivian access refused: both live subscriptions end FORBIDDEN",
			"vehicle", logVehicle(vehicleID), "attempts", RefusedAttempts)
	} else {
		m.logger.Info("rivian access restored: a frame, a REST read or a non-FORBIDDEN answer arrived", "vehicle", logVehicle(vehicleID))
	}
	if o := m.accessObserver(); o != nil {
		o.OnAccessRefused(delta)
	}
	m.markAccess(vehicleID, refused)
	as := m.accessStore()
	if as == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if refused {
		if rctx, ok := m.redisCtx(ctx, vehicleID); ok {
			if err := as.PutAccessRefused(rctx, vehicleID, AccessRefusedTTL); err != nil {
				m.logger.Debug("access refused publish failed", "vehicle", logVehicle(vehicleID), "err", err.Error())
			}
		}
		return
	}
	if err := as.ClearAccessRefused(ctx, vehicleID); err != nil {
		m.logger.Debug("access refused clear failed", "vehicle", logVehicle(vehicleID), "err", err.Error())
	}
}

// refreshAccessRefused keeps a refused vehicle's shared mark alive; it runs on the owner's publish tick.
func (m *StateMonitor) refreshAccessRefused(vehicleID string) {
	if m.client == nil || !m.client.access.isRefused(vehicleID) {
		return
	}
	// The lease-row stamp only has to stay fresher than the alert rule's window, so it is written once a minute, not on every 5 s tick.
	m.mu.Lock()
	due := m.clock().Sub(m.lastAccessMark[vehicleID]) >= accessMarkEvery
	if due {
		if m.lastAccessMark == nil {
			m.lastAccessMark = map[string]time.Time{}
		}
		m.lastAccessMark[vehicleID] = m.clock()
	}
	m.mu.Unlock()
	if due {
		m.markAccess(vehicleID, true)
	}
	as := m.accessStore()
	if as == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if rctx, ok := m.redisCtx(ctx, vehicleID); ok {
		if err := as.PutAccessRefused(rctx, vehicleID, AccessRefusedTTL); err != nil {
			m.logger.Debug("access refused refresh failed", "vehicle", logVehicle(vehicleID), "err", err.Error())
		}
	}
}

// seedAccessRefused carries the previous owner's refused mark over a hand-off, so the Now page does not flicker and the first real frame
// still clears it.
func (m *StateMonitor) seedAccessRefused(ctx context.Context, vehicleID string) {
	as := m.accessStore()
	if as == nil || m.client == nil {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	refused, err := as.GetAccessRefused(rctx, vehicleID)
	if err != nil || !refused {
		return
	}
	if m.client.access.seed(vehicleID) {
		m.markAccess(vehicleID, true)
		if o := m.accessObserver(); o != nil {
			o.OnAccessRefused(1)
		}
	}
}

// forgetAccess drops this pod's view of a vehicle it no longer owns. The shared mark stays for the next owner (it ages out on its own).
func (m *StateMonitor) forgetAccess(vehicleID string) {
	if m.client == nil {
		return
	}
	if m.client.access.forget(vehicleID) {
		if o := m.accessObserver(); o != nil {
			o.OnAccessRefused(-1)
		}
	}
}

// AccessRefused reports whether Rivian currently refuses this account the vehicle: this pod's own view while it owns the vehicle's
// subscriptions, otherwise the owner's mark in the shared store. False when unknown.
func (m *StateMonitor) AccessRefused(ctx context.Context, vehicleID string) bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	_, streaming := m.active[vehicleID]
	m.mu.RUnlock()
	if streaming && m.client != nil {
		return m.client.access.isRefused(vehicleID)
	}
	as := m.accessStore()
	if as == nil {
		return false
	}
	refused, err := as.GetAccessRefused(ctx, vehicleID)
	return err == nil && refused
}

// AccessRefused answers for a user on any pod. A pod that runs the user's monitor answers from it; a pod that runs none (the api role never
// starts monitors) reads the owner's mark straight from the shared store. False when unknown.
func (r *MonitorRegistry) AccessRefused(ctx context.Context, uid uuid.UUID, vehicleID string) bool {
	if r == nil || uid == uuid.Nil {
		return false
	}
	if m := r.For(uid); m != nil {
		return m.AccessRefused(ctx, vehicleID)
	}
	r.mu.RLock()
	factory := r.liveStateStore
	r.mu.RUnlock()
	if factory == nil {
		return false
	}
	as, _ := factory(uid).(AccessStore)
	if as == nil {
		return false
	}
	refused, err := as.GetAccessRefused(ctx, vehicleID)
	return err == nil && refused
}

// waitRefusedProbe holds a VehicleState dial or redial of a refused vehicle until its probe slot, and returns at once for any other
// vehicle. While it waits the vehicle counts as held on purpose (holdingVS), so the stale-subscription watchdog does not call the silence a
// zombie. False when ctx ended first.
func (m *StateMonitor) waitRefusedProbe(ctx context.Context, vehicleID, kind string) bool {
	if m.client == nil {
		return ctx.Err() == nil
	}
	d := m.client.access.probeDelay(vehicleID, kind)
	if d <= 0 {
		return ctx.Err() == nil
	}
	m.mu.Lock()
	already := m.holdingVS[vehicleID]
	if !already {
		if m.holdingVS == nil {
			m.holdingVS = map[string]bool{}
		}
		m.holdingVS[vehicleID] = true
	}
	m.mu.Unlock()
	m.logger.Info("rivian access refused: next probe held back",
		"vehicle", logVehicle(vehicleID), "op", kind, "wait", d.Round(time.Second).String())
	ok := m.client.access.waitProbe(ctx, vehicleID, kind)
	if !already {
		m.mu.Lock()
		delete(m.holdingVS, vehicleID)
		if m.stamp != nil {
			m.stamp[vehicleID] = m.clock() // the watchdog measures from the probe, not from before the wait
		}
		m.mu.Unlock()
	}
	return ok
}
