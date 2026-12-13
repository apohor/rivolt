package rivian

import (
	"errors"
	"sync/atomic"
	"time"

	"github.com/apohor/rivolt/internal/leaseguard"
)

// The reasons a vehicleState subscription is opened again, as rivolt_rivian_ws_reconnects_total{reason} counts them (a small fixed set):
const (
	WSReconnectNudge    = "nudge"     // a periodic refresh asked for a fresh socket (a freshly woken car)
	WSReconnectWatchdog = "watchdog"  // no push for the stale threshold: the watchdog killed the socket
	WSReconnectNoFrames = "no_frames" // the socket ran long enough and never delivered a frame
	WSReconnectError    = "error"     // the subscription ended with an error
	WSReconnectClean    = "clean"     // the subscription returned without one
	WSReconnectLease    = "lease"     // this site does not hold the HA lease: the dial was refused or the stream was closed (not a Rivian fault)
)

// leaseRefusalDelay is the fixed wait (before jitter) between attempts while the lease is not held: it neither counts as a flap nor climbs the
// backoff, so the stream is back within about this long (plus up to 50% jitter) after the site holds the lease again.
const leaseRefusalDelay = 5 * time.Second

// isLeaseRefusal reports whether err is the HA lease refusing or closing the stream.
func isLeaseRefusal(err error) bool {
	return errors.Is(err, ErrLeaseLost) || errors.Is(err, leaseguard.ErrNotHeld)
}

// WSReconnectReasons is every reason, for the counter's zero-fill.
var WSReconnectReasons = []string{WSReconnectNudge, WSReconnectWatchdog, WSReconnectNoFrames, WSReconnectError, WSReconnectClean, WSReconnectLease}

var wsReconnectObserver atomic.Pointer[func(reason string)]

// SetWSReconnectObserver installs the counter hook (main, once, at boot; nil removes it).
func SetWSReconnectObserver(fn func(reason string)) {
	if fn == nil {
		wsReconnectObserver.Store(nil)
		return
	}
	wsReconnectObserver.Store(&fn)
}

func noteWSReconnect(reason string) {
	if fn := wsReconnectObserver.Load(); fn != nil {
		(*fn)(reason)
	}
}

// wsReconnectReason classifies why a subscription ended and will be opened again, in the same order as the loop's log branches: a nudge first, then
// a zombie (the watchdog's kill, or a socket that never delivered a frame for half the stale threshold), then an error, else a clean return.
func wsReconnectReason(nudged, watchdogKilled bool, frames int64, sessionDur time.Duration, err error) string {
	switch {
	case isLeaseRefusal(err):
		return WSReconnectLease
	case nudged:
		return WSReconnectNudge
	case watchdogKilled:
		return WSReconnectWatchdog
	case frames == 0 && sessionDur > wsStaleThreshold/2:
		return WSReconnectNoFrames
	case err != nil:
		return WSReconnectError
	}
	return WSReconnectClean
}

var wsPingObserver atomic.Pointer[func()]

// SetWSPingObserver installs the rivolt_rivian_ws_pings_total hook (main, once, at boot; nil removes it).
func SetWSPingObserver(fn func()) {
	if fn == nil {
		wsPingObserver.Store(nil)
		return
	}
	wsPingObserver.Store(&fn)
}

func noteWSPing() {
	if fn := wsPingObserver.Load(); fn != nil {
		(*fn)()
	}
}
