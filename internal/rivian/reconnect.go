package rivian

import (
	"math/rand"
	"os"
	"time"

	"github.com/coder/websocket"
)

// Reconnect pacing for the WebSocket subscriptions.
//
// Rivian closes every subscription connection about every 3 minutes
// (close code 4420, "Connection TTL expired"), so each Subscribe* loop
// reconnects ~20 times an hour. Each loop used to keep one attempt
// counter for its whole lifetime, never reset, feeding 1<<attempt
// seconds of backoff. A healthy pod's reconnect gap therefore drifted
// with uptime: growing waits for the first ~50 min, then 5 minutes
// down in every 8 until ~4 h, then (once the shift overflowed int64)
// reconnecting within a second forever. Subscription coverage, and
// with it how often the cloud was asked about a sleeping car, depended
// on how long ago the pod was deployed.
//
// reconnectBackoff resets after a healthy session, so a TTL close is
// followed by a ~1 s reconnect at any uptime (what long-running prod
// pods already did), and caps the exponent so it can't overflow.
// Sessions that fail fast still back off 1 s → 2 s → … → 5 min.

const (
	// healthySession: a session that lasted this long wasn't a fast
	// failure, so the next reconnect starts the backoff from scratch.
	healthySession   = 30 * time.Second
	maxReconnectWait = 5 * time.Minute
	// maxAttempt keeps 1<<attempt seconds well inside int64 and above
	// maxReconnectWait (2^9 s = 8.5 min).
	maxAttempt = 9
)

type reconnectBackoff struct {
	attempt int
	started time.Time
	now     func() time.Time // tests
}

func (b *reconnectBackoff) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

// start marks the beginning of a session.
func (b *reconnectBackoff) start() { b.started = b.clock() }

// next returns how long to wait before reconnecting after the session
// that began at the last start.
func (b *reconnectBackoff) next() time.Duration {
	if !b.started.IsZero() && b.clock().Sub(b.started) >= healthySession {
		b.attempt = 0
	}
	wait := time.Duration(1<<b.attempt)*time.Second + time.Duration(rand.Intn(1000))*time.Millisecond
	if wait > maxReconnectWait {
		wait = maxReconnectWait
	}
	if b.attempt < maxAttempt {
		b.attempt++
	}
	return wait
}

// wsTTLCloseCode is the close code Rivian sends when a connection reaches its per-connection TTL (about every 3 minutes). Rivian's own app
// reopens at once on it (delay 0); nothing on our side causes it.
const wsTTLCloseCode websocket.StatusCode = 4420

// fastTTLReopen is RIVOLT_WS_FAST_REOPEN (default off): reopen at once on a 4420 TTL close after a healthy session. Off, every close takes the
// staircase's first step (1-2 s). Flipped on prod through values (GitOps) and measured there: preview has no live Rivian feed.
var fastTTLReopen = ParseBoolEnv(os.Getenv("RIVOLT_WS_FAST_REOPEN"))

func isTTLClose(err error) bool { return err != nil && websocket.CloseStatus(err) == wsTTLCloseCode }

// nextAfter is next for a session that ended with err (with RIVOLT_WS_FAST_REOPEN on): a 4420 TTL close after a healthy session (healthySession or longer) reopens with
// no wait, as the app does, and starts the staircase from scratch. A 4420 on a socket that did not live that long is not the routine TTL
// and takes the normal step up, so a server that closes right after the ack cannot make a hot loop. Every other error: next.
func (b *reconnectBackoff) nextAfter(err error) time.Duration {
	return b.nextAfterWith(err, fastTTLReopen)
}

// nextAfterWith is nextAfter with the flag passed in, so a test can try both settings without writing the package variable that running
// monitors read.
func (b *reconnectBackoff) nextAfterWith(err error, fast bool) time.Duration {
	if fast && isTTLClose(err) && !b.started.IsZero() && b.clock().Sub(b.started) >= healthySession {
		b.attempt = 0
		return 0
	}
	return b.next()
}
