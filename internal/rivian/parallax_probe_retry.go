package rivian

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
)

// A failed SupportedFeatures probe at monitor start must not leave a vehicle off Parallax for the life of the monitor. On Dec 4 the
// probe ran into the client's own rate limit during a roll (Redis unreachable, so each pod ran on the small fallback budget); every
// vehicle that lost the race stayed on vehicleState alone until the next restart. An R1 gets by on that. An R2 reports power state and
// gear only over Parallax, so its drives were never opened: odometer and GPS kept arriving, drives did not.
//
// So a failed probe is retried in the background with a doubling, jittered wait, and the Parallax workers start as soon as the vehicle
// turns out to be eligible. A probe that answers (eligible or not) ends the retries: only an error is retried.
var (
	parallaxProbeRetryBase = 30 * time.Second
	parallaxProbeRetryMax  = 10 * time.Minute
)

// parallaxGate says whether this monitor start runs the Parallax workers. It opens at most once: at start when the probe answered
// AVAILABLE, or later when a retry does.
type parallaxGate struct {
	once sync.Once
	open chan struct{}
}

func newParallaxGate() *parallaxGate { return &parallaxGate{open: make(chan struct{})} }

func (g *parallaxGate) set() { g.once.Do(func() { close(g.open) }) }

func (g *parallaxGate) isOpen() bool {
	select {
	case <-g.open:
		return true
	default:
		return false
	}
}

// whenOpen runs start(ctx) now if the gate is open, or once it opens while ctx lasts. The sleep gate calls this on every wake with a new
// ctx, so a gate that opens while the car sleeps starts the workers at the next wake, and a gate that opens while awake starts them at once.
func (g *parallaxGate) whenOpen(ctx context.Context, start func(context.Context)) {
	if g.isOpen() {
		start(ctx)
		return
	}
	go func() {
		select {
		case <-g.open:
			if ctx.Err() == nil {
				start(ctx)
			}
		case <-ctx.Done():
		}
	}()
}

// retryParallaxProbe asks SupportedFeatures again after a failed start probe until it answers or ctx ends, and opens gate when the
// vehicle advertises Parallax connectivity.
func (m *StateMonitor) retryParallaxProbe(ctx context.Context, vehicleID string, gate *parallaxGate) {
	wait := parallaxProbeRetryBase
	for attempt := 1; ; attempt++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(jitter(wait)):
		}
		pctx, ok := m.permitCtxWait(ctx, vehicleID, CallSiteStart)
		if !ok {
			return
		}
		feats, err := m.supportedFeaturesFor(pctx, vehicleID, false)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if wait *= 2; wait > parallaxProbeRetryMax {
				wait = parallaxProbeRetryMax
			}
			// A refusal by the rate limit says when the budget is back: no earlier (jitter may shorten a wait by up to half).
			if rle := (*ErrRateLimited)(nil); errors.As(err, &rle) && 2*rle.RetryAfter > wait {
				wait = 2 * rle.RetryAfter
			}
			m.logger.Warn("supported-features probe retry failed; still on vehicleState GPS",
				"vehicle", vehicleID, "attempt", attempt, "next_in", wait.String(), "err", err.Error())
			continue
		}
		connectivity := feats[FeatureConnectivityParallax]
		names := make([]string, 0, len(feats))
		for n := range feats {
			names = append(names, n)
		}
		sort.Strings(names)
		eligible := connectivity == FeatureStatusAvailable
		m.logger.Info("supported features after retry", "vehicle", vehicleID, "attempt", attempt,
			"connectivity_parallax", connectivity, "px_state_all", feats[FeatureParallaxVehicleState],
			"features", strings.Join(names, ","), "parallax_started", eligible)
		if m.client != nil {
			m.client.access.setParallax(vehicleID, eligible)
		}
		if eligible {
			gate.set()
		}
		return
	}
}

// ParallaxProbeObserver is optionally implemented by the SleepObserver (main's metrics adapter): told +1 when a monitor's start probe failed
// and its retry begins, and -1 when the retry ends (it answered, or the monitor stopped). The sum is the monitors running without Parallax
// only because the probe has not answered: an R2 records no drives then.
type ParallaxProbeObserver interface {
	OnParallaxProbePending(delta int)
}

// startParallaxRetry runs retryParallaxProbe in the background and counts the vehicle as pending until it ends.
func (m *StateMonitor) startParallaxRetry(ctx context.Context, vehicleID string, gate *parallaxGate) {
	done := m.parallaxProbePending()
	go func() {
		defer done()
		m.retryParallaxProbe(ctx, vehicleID, gate)
	}()
}

// parallaxProbePending counts one pending probe and returns the call that ends it. Both go to the observer the monitor had at the start, so
// the pair always balances.
func (m *StateMonitor) parallaxProbePending() (done func()) {
	m.mu.RLock()
	obs := m.sleepObserver
	m.mu.RUnlock()
	o, ok := obs.(ParallaxProbeObserver)
	if !ok {
		return func() {}
	}
	o.OnParallaxProbePending(1)
	return func() { o.OnParallaxProbePending(-1) }
}
