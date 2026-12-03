package rivian

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func setChargerState(m *StateMonitor, vehicleID, cs string) {
	m.mu.Lock()
	m.cache[vehicleID] = &State{VehicleID: vehicleID, ChargerState: cs}
	m.mu.Unlock()
}

func waitCalls(t *testing.T, n *atomic.Int32, want int32) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for n.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("calls = %d, want at least %d", n.Load(), want)
		}
		time.Sleep(time.Millisecond)
	}
}

func runFetcher(m *StateMonitor, fetch func(context.Context, string) (*LiveSession, error)) context.CancelFunc {
	ctx, cancel := context.WithCancel(context.Background())
	go m.chargingSessionMetadataLoop(ctx, "v", 2*time.Millisecond, fetch)
	return cancel
}

func TestLiveSessionFetchUserActionOncePerSession(t *testing.T) {
	m := NewStateMonitor(nil, nil)
	var calls atomic.Int32
	cancel := runFetcher(m, func(context.Context, string) (*LiveSession, error) {
		calls.Add(1)
		return nil, &UpstreamError{Class: ClassUserAction, Op: "getLiveSessionHistory", HTTPStatus: 403}
	})
	defer cancel()

	setChargerState(m, "v", "charging_active")
	waitCalls(t, &calls, 1)
	time.Sleep(60 * time.Millisecond) // ~30 ticks
	if got := calls.Load(); got != 1 {
		t.Fatalf("user_action calls in one session = %d, want 1", got)
	}

	// Charging ends, a new session starts: one more attempt, then quiet again.
	setChargerState(m, "v", "charging_complete")
	time.Sleep(20 * time.Millisecond)
	setChargerState(m, "v", "charging_active")
	waitCalls(t, &calls, 2)
	time.Sleep(60 * time.Millisecond)
	if got := calls.Load(); got != 2 {
		t.Fatalf("calls after second session = %d, want 2", got)
	}
}

func TestLiveSessionFetchTransientRetries(t *testing.T) {
	m := NewStateMonitor(nil, nil)
	var calls atomic.Int32
	cancel := runFetcher(m, func(context.Context, string) (*LiveSession, error) {
		if calls.Add(1) < 3 {
			return nil, &UpstreamError{Class: ClassTransient, Op: "getLiveSessionHistory", HTTPStatus: 503}
		}
		return &LiveSession{At: time.Now(), Active: true}, nil
	})
	defer cancel()

	setChargerState(m, "v", "charging_active")
	waitCalls(t, &calls, 3)
	time.Sleep(80 * time.Millisecond)
	if got := calls.Load(); got != 3 {
		t.Fatalf("calls = %d, want 3 (two transient failures then success, then no more)", got)
	}
}

func TestLiveSessionFetchPlainErrorRetries(t *testing.T) {
	m := NewStateMonitor(nil, nil)
	var calls atomic.Int32
	cancel := runFetcher(m, func(context.Context, string) (*LiveSession, error) {
		calls.Add(1)
		return nil, errors.New("boom")
	})
	defer cancel()
	setChargerState(m, "v", "charging_active")
	waitCalls(t, &calls, 3)
}
