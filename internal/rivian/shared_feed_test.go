package rivian

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// waitFor polls cond for up to ten seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// sharedPair is a streaming monitor with a live run for vehicle v1 and a started follower monitor, both on unsigned clients (no
// Rivian call can succeed). The test owns the streaming run's cancel.
func sharedPair(t *testing.T) (src, fol *StateMonitor, srcRun context.Context, stopSrc context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	src = NewStateMonitor(NewLive(), nil)
	src.Start(ctx)
	fol = NewStateMonitor(NewLive(), nil)
	fol.Start(ctx)
	srcRun, stopSrc = context.WithCancel(ctx)
	src.mu.Lock()
	src.active["v1"] = stopSrc
	src.activeCtx["v1"] = srcRun
	src.mu.Unlock()
	return src, fol, srcRun, stopSrc
}

func listed(m *StateMonitor, ids ...string) {
	vs := make([]Vehicle, 0, len(ids))
	for _, id := range ids {
		vs = append(vs, Vehicle{ID: id})
	}
	m.mu.Lock()
	m.noteListedLocked(vs)
	m.mu.Unlock()
}

// Dec 5: two accounts held one truck and only the account the lease picked recorded it. A follower whose Rivian list has the vehicle
// records every frame the streaming monitor records (its own cache, so its own /api/state and its own rows), without a subscription
// of its own; when the streaming run ends the fed run ends with it.
func TestFollowerRecordsTheStreamingMonitorsFrames(t *testing.T) {
	src, fol, srcRun, stopSrc := sharedPair(t)
	listed(fol, "v1")

	if !fol.EnsureFed("v1", src, srcRun) {
		t.Fatal("no fed run started")
	}
	if !fol.Fed("v1") || !fol.Subscribed("v1") {
		t.Fatal("the follower does not report its fed run")
	}
	waitFor(t, "the follower to subscribe to the feed", func() bool { return src.feeds.followers("v1") == 1 })

	at := time.Now().UTC().Truncate(time.Second)
	frame := &State{VehicleID: "v1", At: at, Gear: "D", OdometerKm: 1234.5, BatteryLevelPct: 71, SpeedKph: 50}
	src.recordFrame(context.Background(), "v1", nil, frame, true)
	waitFor(t, "the follower to record the frame", func() bool {
		st, _ := fol.Latest("v1")
		return st != nil && st.OdometerKm == 1234.5 && st.At.Equal(at)
	})
	// The follower's copy is its own.
	st, _ := fol.Latest("v1")
	frame.OdometerKm = 9
	if st.OdometerKm != 1234.5 {
		t.Error("the follower's cached frame shares memory with the streaming monitor's")
	}

	sess := &LiveSession{VehicleID: "v1", PowerKW: 7.2, Active: true}
	src.applyLiveSession(context.Background(), "v1", sess)
	waitFor(t, "the follower to apply the charging session", func() bool {
		fol.mu.RLock()
		defer fol.mu.RUnlock()
		s := fol.lastSession["v1"]
		return s != nil && s.PowerKW == 7.2
	})

	// A fed run is not a subscription: the lease heal must still see the vehicle as unstreamed when only a follower runs it.
	reg := &MonitorRegistry{monitors: map[uuid.UUID]*monitorEntry{uuid.New(): {monitor: fol}}}
	if reg.Streaming("v1") {
		t.Error("a fed run counts as streaming: it would hide a vehicle nobody subscribes to from the heal")
	}

	stopSrc()
	waitFor(t, "the fed run to end with the streaming run", func() bool { return !fol.Subscribed("v1") && !fol.Fed("v1") })
	if n := src.feeds.followers("v1"); n != 0 {
		t.Errorf("%d followers left on the streaming monitor", n)
	}
}

// A follower whose Rivian list does not have the vehicle (a sold truck) records nothing from it, and stops when a later list drops it.
func TestFollowerNotInItsRivianListRecordsNothing(t *testing.T) {
	src, fol, srcRun, _ := sharedPair(t)
	listed(fol, "other")

	fol.EnsureFed("v1", src, srcRun)
	waitFor(t, "the fed run to give up", func() bool { return !fol.Subscribed("v1") })
	src.recordFrame(context.Background(), "v1", nil, &State{VehicleID: "v1", At: time.Now(), OdometerKm: 1}, true)
	if st, _ := fol.Latest("v1"); st != nil {
		t.Fatal("an account whose list lacks the vehicle recorded it")
	}

	// Listed at first, then a refreshed list without it: the fed run ends.
	old := feedListingRetry.Load()
	feedListingRetry.Store(10 * time.Millisecond)
	t.Cleanup(func() { feedListingRetry.Store(old) })
	listed(fol, "v1")
	fol.EnsureFed("v1", src, srcRun)
	waitFor(t, "the follower to subscribe", func() bool { return src.feeds.followers("v1") == 1 })
	listed(fol, "other")
	waitFor(t, "the fed run to end once the list dropped the vehicle", func() bool { return !fol.Subscribed("v1") })
}

// A follower whose list was never read does not record until it is: no recording on an account that may not see the truck.
func TestFollowerWaitsForItsFirstRivianList(t *testing.T) {
	src, fol, srcRun, _ := sharedPair(t)
	fol.EnsureFed("v1", src, srcRun)
	src.recordFrame(context.Background(), "v1", nil, &State{VehicleID: "v1", At: time.Now(), OdometerKm: 1}, true)
	time.Sleep(50 * time.Millisecond)
	if st, _ := fol.Latest("v1"); st != nil {
		t.Fatal("recorded before the account's list was read")
	}
	if src.feeds.followers("v1") != 0 {
		t.Fatal("subscribed to the feed before the account's list was read")
	}
}

// When the follower is the one to subscribe (the streaming account's run ended, the lease heal picks it), its fed run gives way to a
// live one; the fed run must not leave the vehicle unsubscribed or forgotten.
func TestEnsureSubscribedReplacesAFedRun(t *testing.T) {
	src, fol, srcRun, _ := sharedPair(t)
	listed(fol, "v1")
	fol.EnsureFed("v1", src, srcRun)
	waitFor(t, "the follower to subscribe", func() bool { return src.feeds.followers("v1") == 1 })

	fol.EnsureSubscribed("v1")
	if fol.Fed("v1") {
		t.Error("still marked fed after a live subscription replaced the fed run")
	}
	if !fol.Subscribed("v1") {
		t.Error("no subscription after EnsureSubscribed")
	}
	waitFor(t, "the fed run to leave the feed", func() bool { return src.feeds.followers("v1") == 0 })
	if !fol.Subscribed("v1") {
		t.Error("the ending fed run removed the live run's entry")
	}
	fol.Unsubscribe("v1")
}

// The streaming monitor never waits on a follower: a full queue drops frames for that follower only.
func TestFeedNeverBlocksTheStreamingMonitor(t *testing.T) {
	h := &feedHub{}
	s := h.subscribe("v1")
	done := make(chan struct{})
	go func() {
		for i := 0; i < feedBuffer+10; i++ {
			h.publish("v1", feedItem{st: State{OdometerKm: float64(i)}})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("publish blocked on a follower that does not read")
	}
	if got := s.dropped.Load(); got != 10 {
		t.Errorf("dropped %d, want 10", got)
	}
	h.unsubscribe("v1", s)
	if h.n.Load() != 0 {
		t.Error("follower count not back to 0")
	}
}

// A list that cannot be read again stops counting once it is older than listingMaxAge: a follower whose reads keep failing stops
// recording instead of trusting a list that may predate the truck's sale.
func TestFollowerStopsWhenItsListGoesStale(t *testing.T) {
	src, fol, srcRun, _ := sharedPair(t)
	old := feedListingRetry.Load()
	feedListingRetry.Store(10 * time.Millisecond)
	t.Cleanup(func() { feedListingRetry.Store(old) })
	var mu sync.Mutex
	now := time.Now()
	fol.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	listed(fol, "v1")
	fol.EnsureFed("v1", src, srcRun)
	waitFor(t, "the follower to subscribe", func() bool { return src.feeds.followers("v1") == 1 })
	if _, known := fol.Listing("v1"); !known {
		t.Fatal("a fresh list is unknown")
	}
	// The unsigned client cannot read the list again: time passes beyond listingMaxAge.
	mu.Lock()
	now = now.Add(listingMaxAge + time.Minute)
	mu.Unlock()
	if _, known := fol.Listing("v1"); known {
		t.Fatal("a list older than listingMaxAge still counts")
	}
	waitFor(t, "the fed run to end on a stale list", func() bool { return !fol.Subscribed("v1") })
}

// The stale-charge janitor never asks Rivian about a vehicle this account follows without a subscription of its own, fed run or
// not; once the account streams the vehicle itself it asks as before.
func TestJanitorMakesNoRESTCallForAFollowedVehicle(t *testing.T) {
	_, fol, _, _ := sharedPair(t)
	rest := 0
	fol.restFn = func(ctx context.Context, vid string) (*State, error) {
		rest++
		return &State{VehicleID: vid, ChargerState: "charging_complete"}, nil
	}
	fol.noteFollower("v1")
	if ok, _ := fol.confirmStillCharging(context.Background(), "v1"); ok || rest != 0 {
		t.Fatalf("follower without a run: confirm=%v, %d REST calls, want none", ok, rest)
	}
	// Its own subscription: the janitor's REST confirm is back.
	run, stop := context.WithCancel(context.Background())
	defer stop()
	fol.mu.Lock()
	fol.active["v1"] = stop
	fol.activeCtx["v1"] = run
	fol.mu.Unlock()
	fol.confirmStillCharging(context.Background(), "v1")
	if rest != 1 {
		t.Errorf("streaming itself: %d REST calls, want 1", rest)
	}
}

// StopFed ends a fed run only: when a live run replaced it in the meantime, the live run stays.
func TestStopFedLeavesALiveRun(t *testing.T) {
	src, fol, srcRun, _ := sharedPair(t)
	listed(fol, "v1")
	fol.EnsureFed("v1", src, srcRun)
	waitFor(t, "the follower to subscribe", func() bool { return src.feeds.followers("v1") == 1 })
	fol.EnsureSubscribed("v1")
	if fol.StopFed("v1") {
		t.Error("StopFed stopped a live run")
	}
	if !fol.Subscribed("v1") {
		t.Error("the live run is gone")
	}
	fol.Unsubscribe("v1")
}
