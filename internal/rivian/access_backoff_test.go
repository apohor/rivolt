package rivian

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// refusedTracker returns a tracker with a controllable clock and a vehicle already refused at that clock's start.
func refusedTracker(t *testing.T, vehicles ...string) (*accessTracker, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	tr := &accessTracker{now: func() time.Time { return now }}
	for _, v := range vehicles {
		tr.setParallax(v, false)
		for i := 0; i < RefusedAttempts; i++ {
			tr.noteEnd(v, opVehicleState, forbidden())
		}
		if !tr.isRefused(v) {
			t.Fatalf("%s did not enter the refused state", v)
		}
	}
	return tr, &now
}

func TestBackoffEnterThenProbeSlowly(t *testing.T) {
	tr, now := refusedTracker(t, "refused")
	maxGap := RefusedProbeInterval + RefusedProbeInterval/4
	minGap := RefusedProbeInterval - RefusedProbeInterval/4

	// Entering opens no free attempt: each call kind waits a full (jittered) interval.
	for _, kind := range []string{opVehicleState, opParallax, probeREST} {
		d := tr.probeDelay("refused", kind)
		if d < minGap-time.Second || d > maxGap {
			t.Fatalf("%s first delay = %v, want within [%v, %v]", kind, d, minGap, maxGap)
		}
	}
	// Retries in between are all held back.
	*now = now.Add(minGap - time.Minute)
	if d := tr.probeDelay("refused", opVehicleState); d <= 0 {
		t.Fatalf("attempt before the slot let through (delay %v)", d)
	}
	// The slot comes: exactly one probe goes out, the next is an interval away again.
	*now = now.Add(maxGap)
	if d := tr.probeDelay("refused", opVehicleState); d != 0 {
		t.Fatalf("probe at the slot delayed by %v", d)
	}
	if d := tr.probeDelay("refused", opVehicleState); d < minGap-time.Second {
		t.Fatalf("second attempt right after a probe: delay %v, want a full interval", d)
	}
	// A probe that ends FORBIDDEN again leaves the state as it was.
	tr.noteEnd("refused", opVehicleState, forbidden())
	if !tr.isRefused("refused") {
		t.Fatal("a FORBIDDEN probe ended the refusal")
	}
}

func TestBackoffOtherVehiclesUnaffected(t *testing.T) {
	tr, _ := refusedTracker(t, "refused")
	for _, kind := range []string{opVehicleState, opParallax, probeREST} {
		if d := tr.probeDelay("healthy", kind); d != 0 {
			t.Fatalf("healthy vehicle delayed on %s by %v", kind, d)
		}
	}
	// Failures on another vehicle do not delay this one either.
	tr.noteEnd("healthy", opVehicleState, forbidden())
	if d := tr.probeDelay("healthy", opVehicleState); d != 0 {
		t.Fatalf("one FORBIDDEN ending delayed a vehicle that is not refused: %v", d)
	}
}

func TestBackoffRecoversOnFrame(t *testing.T) {
	tr, _ := refusedTracker(t, "v")
	tr.noteFrame("v")
	if tr.isRefused("v") {
		t.Fatal("still refused after a frame")
	}
	for _, kind := range []string{opVehicleState, opParallax, probeREST} {
		if d := tr.probeDelay("v", kind); d != 0 {
			t.Fatalf("normal cadence not back on %s: delay %v", kind, d)
		}
	}
}

func TestBackoffRecoversOnNonForbiddenAnswerOnly(t *testing.T) {
	tr, _ := refusedTracker(t, "v")
	for _, code := range []string{"INTERNAL_SERVER_ERROR", "RATE_LIMITED", "SERVICE_UNAVAILABLE", ""} {
		tr.noteEnd("v", opVehicleState, &wsTextError{kind: "ws subscription error", code: code})
		if !tr.isRefused("v") {
			t.Fatalf("code %q ended the refusal: outages and throttles say nothing about access", code)
		}
	}
	var moved []bool
	tr.setObserver(func(_ string, refused bool) { moved = append(moved, refused) })
	tr.noteEnd("v", opVehicleState, &wsTextError{kind: "ws subscription error", code: "BAD_USER_INPUT"})
	if tr.isRefused("v") {
		t.Fatal("a non-FORBIDDEN answer about the truck did not end the refusal")
	}
	if len(moved) != 1 || moved[0] {
		t.Fatalf("moves = %v, want one leave", moved)
	}
	if d := tr.probeDelay("v", opParallax); d != 0 {
		t.Fatalf("delay after recovery = %v", d)
	}
}

// A pod that takes a refused truck over starts a full interval from the hand-off: it never resets to full-rate retries.
func TestBackoffHandOffKeepsSlowCadence(t *testing.T) {
	store := newMemLiveStateStore()
	ctx := context.Background()
	owner, next := newPod(store), newPod(store)
	for _, m := range []*StateMonitor{owner, next} {
		m.mu.Lock()
		m.active = map[string]context.CancelFunc{"v": func() {}}
		m.mu.Unlock()
	}
	for i := 0; i < RefusedAttempts; i++ {
		owner.client.access.noteEnd("v", opVehicleState, forbidden())
		owner.client.access.noteEnd("v", opParallax, forbidden())
	}
	owner.forgetAccess("v")
	next.seedAccessRefused(ctx, "v")
	if !next.client.access.isRefused("v") {
		t.Fatal("new owner did not inherit the refused mark")
	}
	min := RefusedProbeInterval - RefusedProbeInterval/4
	for _, kind := range []string{opVehicleState, opParallax, probeREST} {
		if d := next.client.access.probeDelay("v", kind); d < min-time.Second {
			t.Fatalf("new owner's %s delay = %v, want about a full interval", kind, d)
		}
	}
}

func TestBackoffRESTHeldBackThenProbeRecovers(t *testing.T) {
	now := new(time.Time)
	*now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	m := NewStateMonitor(NewLive(), nil)
	m.client.access.now = func() time.Time { return *now }
	for i := 0; i < RefusedAttempts; i++ {
		m.client.access.noteEnd("v", opVehicleState, forbidden())
		m.client.access.setParallax("v", false)
	}
	var calls atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	m.restFn = func(context.Context, string) (*State, error) {
		calls.Add(1)
		if fail.Load() {
			return nil, &UpstreamError{Class: ClassOutage, Op: "GetVehicleState", ExtCode: "INTERNAL_SERVER_ERROR"}
		}
		return &State{VehicleID: "v"}, nil
	}
	ctx := context.Background()
	if !m.client.access.isRefused("v") {
		t.Fatal("setup: not refused")
	}
	// Between probes the call never reaches the REST function.
	for i := 0; i < 5; i++ {
		if _, err := m.restState(ctx, "v", "periodic_refresh", CallSiteRefreshOnce); err != errRefusedBackoff {
			t.Fatalf("err = %v, want the held-back error", err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("rest calls = %d before the probe slot, want 0", calls.Load())
	}
	// At the slot one probe goes out; an outage answer keeps the refusal and starts the next interval.
	*now = now.Add(2 * RefusedProbeInterval)
	if _, err := m.restState(ctx, "v", "periodic_refresh", CallSiteRefreshOnce); err == nil || err == errRefusedBackoff {
		t.Fatalf("probe err = %v, want the upstream error", err)
	}
	if calls.Load() != 1 || !m.client.access.isRefused("v") {
		t.Fatalf("calls=%d refused=%v after a failed probe, want 1 and still refused", calls.Load(), m.client.access.isRefused("v"))
	}
	if _, err := m.restState(ctx, "v", "periodic_refresh", CallSiteRefreshOnce); err != errRefusedBackoff {
		t.Fatalf("second attempt after a probe: err = %v, want held back", err)
	}
	// The next probe succeeds: the refusal ends and the normal cadence is back at once.
	fail.Store(false)
	*now = now.Add(2 * RefusedProbeInterval)
	if st, err := m.restState(ctx, "v", "periodic_refresh", CallSiteRefreshOnce); err != nil || st == nil {
		t.Fatalf("recovering probe: st=%v err=%v", st, err)
	}
	if m.client.access.isRefused("v") {
		t.Fatal("a successful REST read did not end the refusal")
	}
	if _, err := m.restState(ctx, "v", "periodic_refresh", CallSiteRefreshOnce); err != nil {
		t.Fatalf("normal cadence not back: %v", err)
	}
}

func TestBackoffWaitProbeHonoursDeadlineAndCancel(t *testing.T) {
	tr, _ := refusedTracker(t, "v")
	// A caller with a short deadline is turned away at once, not parked for the interval.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	if tr.waitProbe(ctx, "v", opParallax) {
		t.Fatal("waitProbe let a short-deadline call through before the slot")
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatal("waitProbe waited out a deadline it could not meet")
	}
	// A cancelled caller is released.
	ctx2, cancel2 := context.WithCancel(context.Background())
	done := make(chan bool)
	go func() { done <- tr.waitProbe(ctx2, "v", opParallax) }()
	cancel2()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("cancelled waiter reported go")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled waiter not released")
	}
}

func TestBackoffMonitorHoldWaitsThenGoesAndMarksHold(t *testing.T) {
	old := RefusedProbeInterval
	RefusedProbeInterval = 80 * time.Millisecond
	defer func() { RefusedProbeInterval = old }()
	m := NewStateMonitor(NewLive(), nil)
	for i := 0; i < RefusedAttempts; i++ {
		m.client.access.noteEnd("v", opVehicleState, forbidden())
		m.client.access.setParallax("v", false)
	}
	if !m.client.access.isRefused("v") {
		t.Fatal("setup: not refused")
	}
	held := make(chan bool, 1)
	go func() {
		time.Sleep(20 * time.Millisecond)
		m.mu.RLock()
		held <- m.holdingVS["v"]
		m.mu.RUnlock()
	}()
	start := time.Now()
	if !m.waitRefusedProbe(context.Background(), "v", opVehicleState) {
		t.Fatal("waitRefusedProbe returned false without a cancel")
	}
	if el := time.Since(start); el < 40*time.Millisecond {
		t.Fatalf("went after %v, want a wait of about the interval", el)
	}
	if !<-held {
		t.Fatal("the watchdog was not told the silence is on purpose (holdingVS unset while waiting)")
	}
	m.mu.RLock()
	still := m.holdingVS["v"]
	m.mu.RUnlock()
	if still {
		t.Fatal("holdingVS left set after the wait")
	}
}

type fakeMarker struct {
	mu  sync.Mutex
	log []bool
}

func (f *fakeMarker) MarkAccessRefused(_ context.Context, _ string, refused bool) error {
	f.mu.Lock()
	f.log = append(f.log, refused)
	f.mu.Unlock()
	return nil
}
func (f *fakeMarker) get() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]bool(nil), f.log...)
}

// The lease-row stamp the alert rule reads: set on entering and on every publish tick while refused, on a hand-off seed, cleared on recovery.
func TestAccessMarkerFollowsRefusedState(t *testing.T) {
	store := newMemLiveStateStore()
	m := newPod(store)
	fm := &fakeMarker{}
	m.SetAccessMarker(fm)
	m.mu.Lock()
	m.active = map[string]context.CancelFunc{"v": func() {}}
	m.mu.Unlock()
	for i := 0; i < RefusedAttempts; i++ {
		m.client.access.noteEnd("v", opVehicleState, forbidden())
		m.client.access.noteEnd("v", opParallax, forbidden())
	}
	m.refreshAccessRefused("v")
	m.refreshAccessRefused("v") // within a minute: not written again
	m.client.access.noteFrame("v")
	m.refreshAccessRefused("v") // not refused any more: no stamp
	if got := fm.get(); len(got) != 3 || !got[0] || !got[1] || got[2] {
		t.Fatalf("marks = %v, want enter, refresh, clear", got)
	}

	next := newPod(store)
	fm2 := &fakeMarker{}
	next.SetAccessMarker(fm2)
	next.mu.Lock()
	next.active = map[string]context.CancelFunc{"v": func() {}}
	next.mu.Unlock()
	if err := store.PutAccessRefused(context.Background(), "v", time.Minute); err != nil {
		t.Fatal(err)
	}
	next.seedAccessRefused(context.Background(), "v")
	if got := fm2.get(); len(got) != 1 || !got[0] {
		t.Fatalf("seed marks = %v, want one stamp", got)
	}
}

// A frame (or any recovery) releases the feeds that are waiting for their slot: they do not sleep out the interval.
func TestBackoffRecoveryWakesWaiters(t *testing.T) {
	old := RefusedProbeInterval
	RefusedProbeInterval = time.Hour
	defer func() { RefusedProbeInterval = old }()
	tr, _ := refusedTracker(t, "v")
	done := make(chan bool, 2)
	for _, kind := range []string{opParallax, probeREST} {
		go func(k string) { done <- tr.waitProbe(context.Background(), "v", k) }(kind)
	}
	time.Sleep(50 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("a waiter went before its slot")
	default:
	}
	tr.noteFrame("v")
	for i := 0; i < 2; i++ {
		select {
		case ok := <-done:
			if !ok {
				t.Fatal("waiter reported cancel instead of go")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("a waiter was not released when the refusal ended")
		}
	}
}

// The first slot is fixed on first look: asking again does not redraw it.
func TestBackoffFirstSlotIsStable(t *testing.T) {
	tr, _ := refusedTracker(t, "v")
	first := tr.probeDelay("v", opParallax)
	for i := 0; i < 20; i++ {
		if d := tr.probeDelay("v", opParallax); d != first {
			t.Fatalf("slot redrawn: %v then %v", first, d)
		}
	}
}

// A held-back REST call logs no "rivian rest state" line, so that line counts real Rivian REST calls.
func TestBackoffHeldRESTLogsNothing(t *testing.T) {
	var buf strings.Builder
	m := NewStateMonitor(NewLive(), slog.New(slog.NewTextHandler(&buf, nil)))
	for i := 0; i < RefusedAttempts; i++ {
		m.client.access.noteEnd("v", opVehicleState, forbidden())
		m.client.access.setParallax("v", false)
	}
	m.client.access.noteEnd("v", opVehicleState, forbidden())
	m.restFn = func(context.Context, string) (*State, error) { return &State{}, nil }
	if _, err := m.restState(context.Background(), "v", "periodic_refresh", CallSiteRefreshOnce); err != errRefusedBackoff {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(buf.String(), "rivian rest state") {
		t.Fatalf("held-back call logged: %s", buf.String())
	}
}
