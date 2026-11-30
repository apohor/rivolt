package leaseguard

import (
	"testing"
	"time"
)

// The HA lease timers move together (rivolt-infra cloud/lease/TIMERS.md, invariant b). The infra repo pins the host side: the arbiter TTL
// (cloudflare/lease logic.js TTL_MS) and the host fence point (nodes/lease/lib.sh TTL_FENCE_S, 40 s) in ops/timers/timers_test.py. This test pins
// the app side and its order against them. Changing a number here means changing the infra side in the same release and its page.
const (
	arbiterTTL        = 45 * time.Second // logic.js TTL_MS
	hostFencePoint    = 40 * time.Second // lib.sh TTL_FENCE_S
	arbiterReturnLock = 35 * time.Second // the arbiter refuses /return until cloud_fenced_at + 35 s
)

func TestTimersAgreeWithTheHostFencePoint(t *testing.T) {
	if FenceTTL != hostFencePoint {
		t.Errorf("FenceTTL %v must equal the host fence point %v (TTL_FENCE_S)", FenceTTL, hostFencePoint)
	}
}

func TestTimersOrder(t *testing.T) {
	if arbiterTTL-FenceTTL < 5*time.Second {
		t.Errorf("FenceTTL %v needs at least 5 s under the arbiter TTL %v", FenceTTL, arbiterTTL)
	}
	if BreakGlassBound > CloudBound || CloudBound > FenceTTL {
		t.Errorf("want BreakGlassBound %v <= CloudBound %v <= FenceTTL %v", BreakGlassBound, CloudBound, FenceTTL)
	}
	if CloudBound >= arbiterReturnLock {
		t.Errorf("CloudBound %v must stay under the arbiter's /return lock %v (design: sources.go comment on CloudBound)", CloudBound, arbiterReturnLock)
	}
	if FetchTimeout >= BreakGlassBound {
		t.Errorf("FetchTimeout %v must stay under the shortest reuse bound %v", FetchTimeout, BreakGlassBound)
	}
}
