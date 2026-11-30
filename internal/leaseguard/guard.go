// Package leaseguard is the app side of the HA lease (infra cloud/lease/PLAN-app.md): it keeps a cached view of whether THIS site holds
// the lease, fails closed, and refuses outbound calls and /api/health when it does not.
//
// Everything is behind a mode. Off (the default) wires nothing: a nil *Guard answers "held" and counts nothing.
package leaseguard

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Mode is RIVOLT_LEASE_GUARD.
type Mode string

const (
	Off     Mode = "off"
	Log     Mode = "log"     // count what enforce would refuse, refuse nothing
	Enforce Mode = "enforce" // refuse
)

// ParseMode reads the flag. The empty string is Off; anything unknown is an error (a typo must not silently turn the guard off).
func ParseMode(s string) (Mode, error) {
	switch Mode(s) {
	case "", Off:
		return Off, nil
	case Log, Enforce:
		return Mode(s), nil
	}
	return Off, fmt.Errorf("leaseguard: RIVOLT_LEASE_GUARD=%q (want off, log or enforce)", s)
}

// ErrNotHeld is returned by Check in enforce mode when this site does not hold the lease. A caller treats it as "not attempted": it is not a
// failed delivery, not a retry attempt and not a breaker failure.
var ErrNotHeld = errors.New("leaseguard: this site does not hold the lease")

// Result labels of rivolt_outbound_calls_while_fenced_total.
const (
	ResultRefused           = "refused"
	ResultWouldRefuse       = "would_refuse"
	ResultAllowedBreakGlass = "allowed_breakglass"
)

// Verdict is what a Source concludes from one round of reading.
type Verdict struct {
	Held       bool
	BreakGlass bool          // held only because break-glass is active (labelled on the counter)
	Bound      time.Duration // how long after the request was SENT a held verdict may be reused; <= 0 means not held
}

// Source reads the lease view once. An error is a failed refresh: the last good verdict stays until its bound.
type Source interface {
	Fetch(ctx context.Context) (Verdict, error)
}

// Instant is a reading of both clocks. Mono never goes backwards and (in Go) stops while a VM is suspended; Wall can jump either way.
type Instant struct {
	Mono time.Duration
	Wall time.Time
}

// Clock is injectable for tests.
type Clock func() Instant

// SystemClock reads the real clocks. Mono counts from the first call.
func SystemClock() Clock {
	start := time.Now()
	return func() Instant { return Instant{Mono: time.Since(start), Wall: time.Now().Round(0)} }
}

type entry struct {
	held, breakGlass bool
	sent             Instant
	bound            time.Duration
}

// Guard is the cached view. A nil *Guard is the off guard.
type Guard struct {
	mode   Mode
	src    Source
	clock  Clock
	count  func(client, result string)
	period time.Duration

	mu      sync.RWMutex
	cur     *entry // nil until the first answer: not held
	started bool
}

// Options builds a Guard.
type Options struct {
	Mode   Mode
	Source Source
	Clock  Clock                       // default: SystemClock
	Count  func(client, result string) // the metric; may be nil
	Period time.Duration               // refresh period, default 5 s
}

// New returns nil for Off (nothing is wired) and an error for a mode with no source.
func New(o Options) (*Guard, error) {
	if o.Mode == Off || o.Mode == "" {
		return nil, nil
	}
	if o.Mode != Log && o.Mode != Enforce {
		return nil, fmt.Errorf("leaseguard: unknown mode %q", o.Mode)
	}
	if o.Source == nil {
		return nil, errors.New("leaseguard: mode " + string(o.Mode) + " needs RIVOLT_LEASE_SITE and a lease source")
	}
	g := &Guard{mode: o.Mode, src: o.Source, clock: o.Clock, count: o.Count, period: o.Period}
	if g.clock == nil {
		g.clock = SystemClock()
	}
	if g.period <= 0 {
		g.period = 5 * time.Second
	}
	return g, nil
}

// Mode reports the mode; a nil guard is Off.
func (g *Guard) Mode() Mode {
	if g == nil {
		return Off
	}
	return g.mode
}

// Held reports whether this site holds the lease now. It reads memory only. Nil guard: true (off changes nothing).
func (g *Guard) Held() bool {
	if g == nil {
		return true
	}
	h, _ := g.view()
	return h
}

func (g *Guard) view() (held, breakGlass bool) {
	g.mu.RLock()
	e := g.cur
	g.mu.RUnlock()
	if e == nil || !e.held || e.bound <= 0 {
		return false, false
	}
	now := g.clock()
	// Expired on EITHER clock: a suspend stops Mono, a wall jump forward moves Wall; a wall jump backward cannot extend it (Mono still counts).
	if now.Mono-e.sent.Mono >= e.bound || now.Wall.Sub(e.sent.Wall) >= e.bound || now.Mono < e.sent.Mono {
		return false, false
	}
	return true, e.breakGlass
}

// Check is the outbound gate. Off: nil. Log: counts would_refuse, nil. Enforce: counts refused and returns ErrNotHeld; a call that goes out only
// because break-glass holds the site is counted as allowed_breakglass.
func (g *Guard) Check(_ context.Context, client string) error {
	if g == nil {
		return nil
	}
	held, bg := g.view()
	if held {
		if bg && g.mode == Enforce && g.count != nil {
			g.count(client, ResultAllowedBreakGlass)
		}
		return nil
	}
	if g.mode == Log {
		if g.count != nil {
			g.count(client, ResultWouldRefuse)
		}
		return nil
	}
	if g.count != nil {
		g.count(client, ResultRefused)
	}
	return ErrNotHeld
}

// Refresh reads the source once and stores the answer. A decodable not-held answer replaces the cache at once; an error keeps the last good
// one (until its bound). Exported for tests and for the first call at startup.
func (g *Guard) Refresh(ctx context.Context) {
	if g == nil {
		return
	}
	sent := g.clock()
	v, err := g.src.Fetch(ctx)
	if err != nil {
		return
	}
	e := &entry{held: v.Held && v.Bound > 0, breakGlass: v.BreakGlass, sent: sent, bound: v.Bound}
	g.mu.Lock()
	g.cur = e
	g.mu.Unlock()
}

// Run refreshes every period until ctx ends. Requests never wait on it.
func (g *Guard) Run(ctx context.Context) {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.started {
		g.mu.Unlock()
		return
	}
	g.started = true
	g.mu.Unlock()
	g.Refresh(ctx)
	t := time.NewTicker(g.period)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			g.Refresh(ctx)
		}
	}
}
