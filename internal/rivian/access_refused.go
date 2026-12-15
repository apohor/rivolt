package rivian

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
)

// When Rivian stops giving an account access to a truck, both live subscriptions (VehicleState and ParallaxMessages) end with the GraphQL
// code FORBIDDEN on every attempt, and nothing is recorded. The tracker below turns that pattern into a per-vehicle "refused" state the
// Now page can say out loud. A refused vehicle is then probed slowly instead of retried (see "Slow probing" below): Rivian answers every
// attempt the same way, so retrying at full rate only adds load on the account's token that its other vehicles share.

// RefusedAttempts is how many consecutive subscription attempts must end with FORBIDDEN, on each of the VehicleState and the Parallax
// subscription, before a vehicle counts as refused. Any other ending (rate limit, outage, close code 4420, an internal error) resets that
// subscription's count, so those never add up to a refusal.
const RefusedAttempts = 3

const (
	opVehicleState = "VehicleState"
	opParallax     = "ParallaxMessages"
)

// accessCodeForbidden is the GraphQL extensions.code Rivian sends when the account may not read the truck.
const accessCodeForbidden = "FORBIDDEN"

// wsErrCode is the GraphQL extensions.code a subscription error carries ("" when it carries none).
func wsErrCode(err error) string {
	var wte *wsTextError
	if errors.As(err, &wte) {
		return wte.code
	}
	return ""
}

type accessCount struct{ vs, px int }

// accessTracker counts, per vehicle, consecutive FORBIDDEN subscription endings. The zero value is ready to use.
type accessTracker struct {
	mu      sync.Mutex
	counts  map[string]accessCount
	refused map[string]bool
	// noPx holds the vehicles this pod knows have no Parallax connectivity (the start probe's answer, or Parallax is off). Their Parallax
	// ending counts are ignored: only VehicleState decides. (The battery-state subscription still opens for every vehicle and its endings are
	// counted, but without Parallax connectivity they say nothing about access.)
	noPx   map[string]bool
	onMove func(vehicleID string, refused bool)
	// refusedAt is when each refused vehicle was marked here (entered, or seeded at a hand-off). nextProbe holds, per vehicle and per call
	// kind (the subscription operation, or probeREST), the earliest time the next attempt may go out. A kind with no entry may go out at
	// refusedAt plus one interval, so a pod that takes the vehicle over starts a full interval from its hand-off, never at full rate.
	refusedAt map[string]time.Time
	nextProbe map[string]map[string]time.Time
	// wake holds, per refused vehicle with waiters, a channel closed when its refusal ends.
	wake map[string]chan struct{}
	// now is the clock; nil means time.Now (tests set it).
	now func() time.Time
}

// Slow probing. A refused vehicle's subscriptions and REST refresh go out at most once per RefusedProbeInterval each (plus or minus a
// quarter, so replicas and vehicles do not line up). A real frame, or a successful REST read, ends the refusal and the normal cadence
// returns at once; a probe that ends FORBIDDEN again changes nothing.
const probeREST = "rest"

// RefusedProbeInterval is the gap between attempts, per call kind, for a vehicle in the refused state. A var so tests can shrink it.
var RefusedProbeInterval = 20 * time.Minute

func (t *accessTracker) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

// probeGap is one jittered interval: 0.75 to 1.25 times RefusedProbeInterval.
func probeGap() time.Duration {
	d := RefusedProbeInterval
	return d - d/4 + time.Duration(rand.Int64N(int64(d/2)+1))
}

// probeDelay says how long a call of the given kind for vehicleID must wait: 0 when the vehicle is not refused, or when its probe slot has
// come (the slot is then taken: the next one is a gap away).
func (t *accessTracker) probeDelay(vehicleID, kind string) time.Duration {
	d, _ := t.probeDelayWake(vehicleID, kind)
	return d
}

// probeDelayWake is probeDelay plus a channel that is closed when this vehicle's refusal ends, so a waiter does not sleep out its slot after
// the vehicle is readable again. The channel is nil when there is no wait.
func (t *accessTracker) probeDelayWake(vehicleID, kind string) (time.Duration, <-chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	since, ok := t.refusedAt[vehicleID]
	if !ok || !t.refused[vehicleID] {
		return 0, nil
	}
	now := t.clock()
	if t.nextProbe == nil {
		t.nextProbe = map[string]map[string]time.Time{}
	}
	if t.nextProbe[vehicleID] == nil {
		t.nextProbe[vehicleID] = map[string]time.Time{}
	}
	slot, ok := t.nextProbe[vehicleID][kind]
	if !ok {
		// The first slot is fixed on first look, not redrawn on every call.
		slot = since.Add(probeGap())
		t.nextProbe[vehicleID][kind] = slot
	}
	if now.Before(slot) {
		if t.wake == nil {
			t.wake = map[string]chan struct{}{}
		}
		ch := t.wake[vehicleID]
		if ch == nil {
			ch = make(chan struct{})
			t.wake[vehicleID] = ch
		}
		return slot.Sub(now), ch
	}
	t.nextProbe[vehicleID][kind] = now.Add(probeGap())
	return 0, nil
}

// errRefusedBackoff is what a call returns, without reaching Rivian, when its vehicle is refused and its probe slot has not come.
var errRefusedBackoff = errors.New("rivian: access refused, call held back until the next probe")

// waitProbe blocks until a call of this kind may go out. False when ctx ended first. A ctx whose deadline falls before the slot returns
// false at once instead of waiting it out.
func (t *accessTracker) waitProbe(ctx context.Context, vehicleID, kind string) bool {
	for {
		d, wake := t.probeDelayWake(vehicleID, kind)
		if d <= 0 {
			return ctx.Err() == nil
		}
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) < d {
			return false
		}
		timer := time.NewTimer(d)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-wake:
			timer.Stop() // the refusal ended: look again, the delay is now 0
		case <-timer.C:
		}
	}
}

// setParallax tells the tracker whether a vehicle has Parallax connectivity. Without it the Parallax count is ignored and the vehicle is
// refused after RefusedAttempts consecutive FORBIDDEN endings of VehicleState alone: its Parallax feeds are not reliable evidence either way, so
// "both feeds" could never be met and it would never be marked. Unknown (a failed probe) counts as having it, which keeps the both-feeds rule.
func (t *accessTracker) setParallax(vehicleID string, has bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if has {
		delete(t.noPx, vehicleID)
		return
	}
	if t.noPx == nil {
		t.noPx = map[string]bool{}
	}
	t.noPx[vehicleID] = true
}

// setObserver registers fn, called (outside the tracker's lock) each time a vehicle enters or leaves the refused state.
func (t *accessTracker) setObserver(fn func(vehicleID string, refused bool)) {
	t.mu.Lock()
	t.onMove = fn
	t.mu.Unlock()
}

func (t *accessTracker) move(vehicleID string, refused bool) {
	t.mu.Lock()
	fn := t.onMove
	t.mu.Unlock()
	if fn != nil {
		fn(vehicleID, refused)
	}
}

// noteEnd records how one subscription attempt ended. err is the error the attempt returned.
func (t *accessTracker) noteEnd(vehicleID, op string, err error) {
	if vehicleID == "" || (op != opVehicleState && op != opParallax) {
		return
	}
	forbidden := strings.EqualFold(wsErrCode(err), accessCodeForbidden)
	t.mu.Lock()
	if t.counts == nil {
		t.counts = map[string]accessCount{}
	}
	c := t.counts[vehicleID]
	switch {
	case op == opVehicleState && forbidden:
		c.vs++
	case op == opVehicleState:
		c.vs = 0
	case forbidden:
		c.px++
	default:
		c.px = 0
	}
	t.counts[vehicleID] = c
	enter := c.vs >= RefusedAttempts && (c.px >= RefusedAttempts || t.noPx[vehicleID]) && !t.refused[vehicleID]
	if enter {
		if t.refused == nil {
			t.refused = map[string]bool{}
		}
		t.refused[vehicleID] = true
		t.markRefusedLocked(vehicleID)
	}
	// A non-FORBIDDEN answer from Rivian about this truck (not an outage or a rate limit) ends a refusal, like a frame does.
	leave := !forbidden && t.refused[vehicleID] && isAnswerCode(wsErrCode(err))
	if leave {
		t.clearLocked(vehicleID)
	}
	t.mu.Unlock()
	if leave {
		t.move(vehicleID, false)
	}
	if enter {
		t.move(vehicleID, true)
	}
}

// noteFrame records a real data frame on either subscription: the truck is readable, so the counts reset and a refusal ends.
func (t *accessTracker) noteFrame(vehicleID string) {
	t.mu.Lock()
	leave := t.refused[vehicleID]
	t.clearLocked(vehicleID)
	t.mu.Unlock()
	if leave {
		t.move(vehicleID, false)
	}
}

// seed marks vehicleID refused without announcing it: a pod that takes a truck over starts from what the previous owner published, so the
// first real frame still clears it.
func (t *accessTracker) seed(vehicleID string) (added bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.refused == nil {
		t.refused = map[string]bool{}
	}
	added = !t.refused[vehicleID]
	t.refused[vehicleID] = true
	if added {
		t.markRefusedLocked(vehicleID)
	}
	return added
}

func (t *accessTracker) isRefused(vehicleID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.refused[vehicleID]
}

// forget drops a vehicle this pod no longer owns, without announcing a change: the state lives on in the shared store for the next owner.
func (t *accessTracker) forget(vehicleID string) (wasRefused bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	wasRefused = t.refused[vehicleID]
	t.clearLocked(vehicleID)
	delete(t.noPx, vehicleID)
	return wasRefused
}

// SetAccessObserver registers fn for refused-state changes on this client's vehicles (the monitor publishes them to the shared store).
func (c *LiveClient) SetAccessObserver(fn func(vehicleID string, refused bool)) {
	c.access.setObserver(fn)
}

// markRefusedLocked stamps when the vehicle became refused here and drops any probe slots left from an earlier refusal.
func (t *accessTracker) markRefusedLocked(vehicleID string) {
	if t.refusedAt == nil {
		t.refusedAt = map[string]time.Time{}
	}
	t.refusedAt[vehicleID] = t.clock()
	delete(t.nextProbe, vehicleID)
}

// clearLocked ends a vehicle's refusal and its failure counts and probe slots.
func (t *accessTracker) clearLocked(vehicleID string) {
	delete(t.counts, vehicleID)
	delete(t.refused, vehicleID)
	delete(t.refusedAt, vehicleID)
	delete(t.nextProbe, vehicleID)
	if ch := t.wake[vehicleID]; ch != nil {
		close(ch)
		delete(t.wake, vehicleID)
	}
}

// isAnswerCode reports a GraphQL code that is a real answer about the truck rather than a failure of Rivian's side or a throttle: those
// say nothing about access, so they leave a refusal in place.
func isAnswerCode(code string) bool {
	c := strings.ToUpper(code)
	if c == "" || c == strings.ToUpper(accessCodeForbidden) {
		return false
	}
	for _, bad := range []string{"INTERNAL", "UNAVAILABLE", "TIMEOUT", "RATE", "THROTTL", "TOO_MANY", "OVERLOAD"} {
		if strings.Contains(c, bad) {
			return false
		}
	}
	return true
}
