package rivian

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/apohor/rivolt/internal/leaseguard"
)

// A refused dial or a stream closed by the lease is not a Rivian fault: the loop waits a fixed short time, never climbs the backoff, never asks the
// hold, and ends only with the context.
func TestSubscribeLoopLeaseRefusalDoesNotClimbTheBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var waits []time.Duration
	n := 0
	holdCalls := 0
	errsIn := []error{leaseguard.ErrNotHeld, fmt.Errorf("dial: %w", leaseguard.ErrNotHeld), ErrLeaseLost, leaseguard.ErrNotHeld, leaseguard.ErrNotHeld, leaseguard.ErrNotHeld}
	err := subscribeLoop(ctx, func(context.Context) error {
		if n >= len(errsIn) {
			cancel()
			return errors.New("unreachable")
		}
		n++
		return errsIn[n-1]
	}, func(context.Context) (bool, error) { holdCalls++; return false, nil },
		func(d time.Duration) <-chan time.Time { waits = append(waits, d); return time.After(time.Millisecond) })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	// the one extra wait and hold call belong to the final plain error that makes the test stop
	if len(waits) != len(errsIn)+1 || holdCalls != 1 {
		t.Fatalf("waits=%d holdCalls=%d, want %d waits and the hold asked only for the final plain error", len(waits), holdCalls, len(errsIn)+1)
	}
	for i, w := range waits[:len(errsIn)] {
		if w > leaseRefusalDelay*3/2 || w < leaseRefusalDelay/2 {
			t.Errorf("wait %d = %s: want the fixed lease delay (%s) with jitter, not a climbing backoff", i, w, leaseRefusalDelay)
		}
	}
}

func TestWSReconnectReasonLeaseRefusal(t *testing.T) {
	for _, err := range []error{leaseguard.ErrNotHeld, fmt.Errorf("x: %w", ErrLeaseLost)} {
		// even after a long session with no frames, which would read as a zombie otherwise
		if got := wsReconnectReason(false, false, 0, time.Hour, err); got != WSReconnectLease {
			t.Errorf("%v: reason %q, want %q", err, got, WSReconnectLease)
		}
	}
	if got := wsReconnectReason(false, false, 3, time.Minute, errors.New("boom")); got != WSReconnectError {
		t.Errorf("a real error: %q", got)
	}
}
