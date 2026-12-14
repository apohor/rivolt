package rivian

import (
	"errors"
	"strings"
	"sync"
)

// When Rivian stops giving an account access to a truck, both live subscriptions (VehicleState and ParallaxMessages) end with the GraphQL
// code FORBIDDEN on every attempt, and nothing is recorded. The tracker below turns that pattern into a per-vehicle "refused" state the
// Now page can say out loud. It changes no retry or backoff behaviour: it only watches how subscriptions end.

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
	}
	t.mu.Unlock()
	if enter {
		t.move(vehicleID, true)
	}
}

// noteFrame records a real data frame on either subscription: the truck is readable, so the counts reset and a refusal ends.
func (t *accessTracker) noteFrame(vehicleID string) {
	t.mu.Lock()
	delete(t.counts, vehicleID)
	leave := t.refused[vehicleID]
	delete(t.refused, vehicleID)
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
	delete(t.counts, vehicleID)
	delete(t.refused, vehicleID)
	delete(t.noPx, vehicleID)
	return wasRefused
}

// SetAccessObserver registers fn for refused-state changes on this client's vehicles (the monitor publishes them to the shared store).
func (c *LiveClient) SetAccessObserver(fn func(vehicleID string, refused bool)) {
	c.access.setObserver(fn)
}
