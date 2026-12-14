package rivian

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// refuseFirst is a RateLimiter that refuses the first n calls, as the pod's fallback budget did during the Dec 4 roll.
type refuseFirst struct {
	n     int32
	calls atomic.Int32
}

func (r *refuseFirst) Allow(context.Context, string) (bool, time.Duration) {
	if r.calls.Add(1) <= r.n {
		return false, time.Millisecond
	}
	return true, 0
}

func fastProbeRetry(t *testing.T) {
	t.Helper()
	base, max := parallaxProbeRetryBase, parallaxProbeRetryMax
	parallaxProbeRetryBase, parallaxProbeRetryMax = 2*time.Millisecond, 8*time.Millisecond
	t.Cleanup(func() { parallaxProbeRetryBase, parallaxProbeRetryMax = base, max })
}

func waitOpen(t *testing.T, g *parallaxGate, d time.Duration) bool {
	t.Helper()
	select {
	case <-g.open:
		return true
	case <-time.After(d):
		return false
	}
}

// The Dec 4 failure: the start probe is refused by the client's own rate limit. The retry gets through once the budget is back, the
// gate opens, and the Parallax workers that the sleep gate registered start (an R2 gets its power state and gear from them).
func TestRateLimitedStartProbeIsRetriedAndStartsParallax(t *testing.T) {
	fastProbeRetry(t)
	var hits atomic.Int32
	m := featuresPod(t, &hits, 0, nil, false)
	rl := &refuseFirst{n: 3}
	m.client.WithRateLimit(rl)

	if _, err := m.supportedFeaturesFor(context.Background(), "veh-a", false); err == nil {
		t.Fatal("the start probe was not refused")
	} else if rle := (*ErrRateLimited)(nil); !errors.As(err, &rle) {
		t.Fatalf("start probe error %T %v, want ErrRateLimited", err, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gate := newParallaxGate()
	var started atomic.Int32
	gate.whenOpen(ctx, func(context.Context) { started.Add(1) }) // registered before the retry succeeds, as on a sleeping or quiet start
	go m.retryParallaxProbe(ctx, "veh-a", gate)

	if !waitOpen(t, gate, 2*time.Second) {
		t.Fatalf("gate still closed after %d limiter calls, %d gateway hits", rl.calls.Load(), hits.Load())
	}
	deadline := time.Now().Add(time.Second)
	for started.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if started.Load() != 1 {
		t.Fatalf("Parallax workers started %d times, want 1", started.Load())
	}
	if hits.Load() != 1 {
		t.Errorf("gateway hit %d times, want 1 (the refused calls never leave the pod)", hits.Load())
	}
}

// A probe that answers ends the retries, eligible or not: a vehicle without Parallax connectivity is not asked again.
func TestProbeRetryStopsOnAnAnswerWithoutParallax(t *testing.T) {
	fastProbeRetry(t)
	var hits atomic.Int32
	m := featuresPod(t, &hits, 0, nil, false)
	gate := newParallaxGate()
	done := make(chan struct{})
	go func() { m.retryParallaxProbe(context.Background(), "veh-b", gate); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("retry loop did not end on an answer")
	}
	if gate.isOpen() {
		t.Error("gate opened for a vehicle that advertises UNAVAILABLE")
	}
	if hits.Load() != 1 {
		t.Errorf("gateway hit %d times, want 1", hits.Load())
	}
}

// The retries end with the monitor's context, and the wait between them is capped.
func TestProbeRetryEndsWithItsContext(t *testing.T) {
	fastProbeRetry(t)
	var hits atomic.Int32
	m := featuresPod(t, &hits, 0, nil, false)
	rl := &refuseFirst{n: 1 << 30}
	m.client.WithRateLimit(rl)
	ctx, cancel := context.WithCancel(context.Background())
	gate := newParallaxGate()
	done := make(chan struct{})
	go func() { m.retryParallaxProbe(ctx, "veh-a", gate); close(done) }()
	deadline := time.Now().Add(2 * time.Second)
	for rl.calls.Load() < 5 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := rl.calls.Load(); n < 5 {
		t.Errorf("only %d attempts in 2s with an 8ms cap", n)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("retry loop outlived its context")
	}
	if gate.isOpen() || hits.Load() != 0 {
		t.Errorf("gate open %v, gateway hits %d; want closed, 0", gate.isOpen(), hits.Load())
	}
}

// whenOpen: an open gate starts at once; a closed one starts on open while its context lasts, and never after the context ends (the car
// fell asleep: the next wake registers again with a fresh context).
func TestParallaxGateWhenOpen(t *testing.T) {
	g := newParallaxGate()
	ctxDead, cancelDead := context.WithCancel(context.Background())
	ctxLive, cancelLive := context.WithCancel(context.Background())
	defer cancelLive()
	var dead, live atomic.Int32
	g.whenOpen(ctxDead, func(context.Context) { dead.Add(1) })
	g.whenOpen(ctxLive, func(context.Context) { live.Add(1) })
	cancelDead()
	time.Sleep(10 * time.Millisecond)
	g.set()
	g.set() // idempotent
	deadline := time.Now().Add(time.Second)
	for live.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if live.Load() != 1 || dead.Load() != 0 {
		t.Fatalf("live started %d, dead started %d; want 1, 0", live.Load(), dead.Load())
	}
	var now atomic.Int32
	g.whenOpen(ctxLive, func(context.Context) { now.Add(1) })
	if now.Load() != 1 {
		t.Error("an open gate did not start synchronously")
	}
}

// Through run(): the start probe fails (a GraphQL error), the retry answers AVAILABLE, and the Parallax GNSS topic is subscribed. Without the
// retry in run() the probe is made once and no Parallax topic is ever subscribed.
func TestRunStartsParallaxAfterAFailedStartProbe(t *testing.T) {
	fastProbeRetry(t)
	var featCalls atomic.Int32
	var mu sync.Mutex
	var rvms []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"graphql-transport-ws"}})
			if err != nil {
				return
			}
			ctx := r.Context()
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
			_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"connection_ack"}`))
			for {
				_, data, err := c.Read(ctx)
				if err != nil {
					return
				}
				var f struct {
					ID, Type string
					Payload  struct{ Variables struct{ RVMs []string } }
				}
				if json.Unmarshal(data, &f) == nil && f.Type == "subscribe" {
					mu.Lock()
					rvms = append(rvms, f.Payload.Variables.RVMs...)
					mu.Unlock()
				}
			}
		}
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), `"operationName":"SupportedFeatures"`) {
			if featCalls.Add(1) == 1 {
				_, _ = io.WriteString(w, `{"errors":[{"message":"boom"}]}`)
				return
			}
			_, _ = io.WriteString(w, `{"data":{"currentUser":{"vehicles":[{"id":"veh","vehicle":{"vehicleState":{"supportedFeatures":[{"name":"VEHICLE_CONNECTIVITY_PARALLAX","status":"AVAILABLE"}]}}}]}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":{}}`)
	}))
	defer srv.Close()
	c := NewLive()
	c.endpoint = srv.URL + "/gateway"
	c.wsEndpointOverride = "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	c.Restore(Session{CSRFToken: "fake-csrf", AppSessionToken: "fake-app", UserSessionToken: "fake-user", AuthenticatedAt: time.Now()})
	m := NewStateMonitor(c, nil)
	m.parallaxGPS, m.parallaxDriveDynamics = true, true
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.run(ctx, "veh"); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	got := false
	for time.Now().Before(deadline) && !got {
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		got = slices.Contains(rvms, "dynamics.vehicle.gnss")
		mu.Unlock()
	}
	cancel()
	<-done
	t.Logf("SupportedFeatures calls=%d rvms=%v", featCalls.Load(), rvms)
	if featCalls.Load() < 2 {
		t.Fatalf("probe not retried: %d calls", featCalls.Load())
	}
	if !got {
		t.Fatal("no Parallax gnss subscription after the retry answered AVAILABLE")
	}
}

type pendingCounter struct{ n atomic.Int32 }

func (c *pendingCounter) OnSleepEnded(string, time.Duration, bool) {}
func (c *pendingCounter) OnParallaxProbePending(delta int)         { c.n.Add(int32(delta)) }

// A failed start probe counts the vehicle as pending (rivolt_rivian_parallax_probe_pending) until its retry answers, and the count also
// comes back down when the monitor stops before any retry answered.
func TestParallaxRetryCountsPendingUntilItEnds(t *testing.T) {
	fastProbeRetry(t)
	var hits atomic.Int32
	m := featuresPod(t, &hits, 0, nil, false)
	rl := &refuseFirst{n: 3}
	m.client.WithRateLimit(rl)
	obs := &pendingCounter{}
	m.SetSleepObserver(obs)

	gate := newParallaxGate()
	m.startParallaxRetry(context.Background(), "veh-a", gate)
	if got := obs.n.Load(); got != 1 {
		t.Fatalf("pending right after the start = %d, want 1", got)
	}
	if !waitOpen(t, gate, 2*time.Second) {
		t.Fatal("gate did not open")
	}
	deadline := time.Now().Add(time.Second)
	for obs.n.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := obs.n.Load(); got != 0 {
		t.Errorf("pending after the retry answered = %d, want 0", got)
	}

	// Never answers: the count drops when the monitor's context ends.
	m.client.WithRateLimit(&refuseFirst{n: 1 << 30})
	ctx, cancel := context.WithCancel(context.Background())
	m.startParallaxRetry(ctx, "veh-b", newParallaxGate())
	time.Sleep(20 * time.Millisecond)
	if got := obs.n.Load(); got != 1 {
		t.Fatalf("pending while retrying = %d, want 1", got)
	}
	cancel()
	deadline = time.Now().Add(time.Second)
	for obs.n.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := obs.n.Load(); got != 0 {
		t.Errorf("pending after the monitor stopped = %d, want 0", got)
	}
}

// The retry's answer tells the access tracker whether the vehicle has a Parallax subscription: a refused truck without one is marked on
// VehicleState alone (access_refused.go).
func TestProbeRetryAnswerSetsTheTrackersParallaxKnowledge(t *testing.T) {
	fastProbeRetry(t)
	var hits atomic.Int32
	m := featuresPod(t, &hits, 0, nil, false)
	m.client.access.setParallax("veh-a", false) // as if the start probe had not yet answered for a Parallax truck
	m.client.access.setParallax("veh-b", true)
	m.retryParallaxProbe(context.Background(), "veh-a", newParallaxGate())
	m.retryParallaxProbe(context.Background(), "veh-b", newParallaxGate())
	m.client.access.mu.Lock()
	defer m.client.access.mu.Unlock()
	if m.client.access.noPx["veh-a"] {
		t.Error("veh-a advertises Parallax but is still marked as having none")
	}
	if !m.client.access.noPx["veh-b"] {
		t.Error("veh-b advertises no Parallax but is not marked as having none")
	}
}

// runAccessProbe starts a monitor run for vehicle "veh" against a gateway whose SupportedFeatures answer is features ("" answers an error
// every time), and returns the monitor, a stop func and the number of SupportedFeatures calls so far.
func runAccessProbe(t *testing.T, features string) (*StateMonitor, func(), *atomic.Int32) {
	t.Helper()
	fastProbeRetry(t)
	var featCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"graphql-transport-ws"}})
			if err != nil {
				return
			}
			ctx := r.Context()
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
			_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"connection_ack"}`))
			for {
				if _, _, err := c.Read(ctx); err != nil {
					return
				}
			}
		}
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), `"operationName":"SupportedFeatures"`) {
			featCalls.Add(1)
			if features == "" {
				_, _ = io.WriteString(w, `{"errors":[{"message":"boom"}]}`)
				return
			}
			_, _ = io.WriteString(w, features)
			return
		}
		_, _ = io.WriteString(w, `{"data":{}}`)
	}))
	t.Cleanup(srv.Close)
	c := NewLive()
	c.endpoint = srv.URL + "/gateway"
	c.wsEndpointOverride = "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	c.Restore(Session{CSRFToken: "fake-csrf", AppSessionToken: "fake-app", UserSessionToken: "fake-user", AuthenticatedAt: time.Now()})
	m := NewStateMonitor(c, nil)
	m.parallaxGPS, m.parallaxDriveDynamics = true, true
	obs := &pendingCounter{}
	m.SetSleepObserver(obs)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.run(ctx, "veh"); close(done) }()
	// The probe retry outlives run(): stop waits until it has ended (its pending count is back to 0), so it no longer reads the retry
	// timings that fastProbeRetry's cleanup restores.
	return m, func() {
		cancel()
		<-done
		for deadline := time.Now().Add(5 * time.Second); obs.n.Load() != 0 && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
	}, &featCalls
}

func hasNoParallaxMark(m *StateMonitor) bool {
	m.client.access.mu.Lock()
	defer m.client.access.mu.Unlock()
	return m.client.access.noPx["veh"]
}

// The start probe tells the access tracker, before the first subscription ends, that a vehicle without Parallax connectivity has no Parallax
// subscription; three VehicleState FORBIDDEN endings then mark it refused. A vehicle that does have Parallax is not flagged.
func TestStartProbeTellsTheTrackerWhetherTheVehicleHasParallax(t *testing.T) {
	for _, tc := range []struct {
		name     string
		features string
		want     bool
	}{
		{"listed without Parallax", `{"data":{"currentUser":{"vehicles":[{"id":"veh","vehicle":{"vehicleState":{"supportedFeatures":[{"name":"VEHICLE_CONNECTIVITY_PARALLAX","status":"UNAVAILABLE"}]}}}]}}}`, true},
		{"missing from the answer", `{"data":{"currentUser":{"vehicles":[]}}}`, true},
		{"has Parallax", `{"data":{"currentUser":{"vehicles":[{"id":"veh","vehicle":{"vehicleState":{"supportedFeatures":[{"name":"VEHICLE_CONNECTIVITY_PARALLAX","status":"AVAILABLE"}]}}}]}}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, stop, calls := runAccessProbe(t, tc.features)
			defer stop()
			deadline := time.Now().Add(5 * time.Second)
			for calls.Load() == 0 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			// The answer is handled: poll for the mark; for "not flagged" give the handler the same time to (wrongly) set it.
			for end := time.Now().Add(time.Second); time.Now().Before(end) && hasNoParallaxMark(m) != tc.want; {
				time.Sleep(5 * time.Millisecond)
			}
			if !tc.want {
				time.Sleep(200 * time.Millisecond)
			}
			if got := hasNoParallaxMark(m); got != tc.want {
				t.Fatalf("no-Parallax mark = %v, want %v", got, tc.want)
			}
			if tc.want {
				for i := 0; i < RefusedAttempts; i++ {
					m.client.access.noteEnd("veh", opVehicleState, forbidden())
				}
				if !m.client.access.isRefused("veh") {
					t.Fatal("not refused after N VehicleState FORBIDDEN endings with no Parallax")
				}
			}
		})
	}
}

// A probe that fails is unknown, not "no Parallax": the flag stays unset (the both-feeds rule) until the retry answers.
func TestFailedStartProbeLeavesTheNoParallaxMarkUnset(t *testing.T) {
	m, stop, calls := runAccessProbe(t, "")
	defer stop()
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if calls.Load() < 2 {
		t.Fatalf("probe not retried: %d calls", calls.Load())
	}
	if hasNoParallaxMark(m) {
		t.Fatal("a failed probe marked the vehicle as having no Parallax")
	}
	for i := 0; i < RefusedAttempts; i++ {
		m.client.access.noteEnd("veh", opVehicleState, forbidden())
	}
	if m.client.access.isRefused("veh") {
		t.Fatal("VehicleState alone refused a vehicle whose probe has not answered")
	}
}
