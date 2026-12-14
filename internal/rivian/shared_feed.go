package rivian

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Shared vehicles: one truck, several Rivolt accounts.
//
// Two Rivolt accounts can hold the same Rivian vehicle (a couple who each signed up, an owner with a second account). The lease
// coordinator keeps one subscription per Rivian vehicle id, on the monitor of the account ownerOf picks, and before this only that
// account recorded: the other account's vehicle row stopped the moment ownership moved (Dec 5).
//
// Now the monitor that streams the vehicle hands every frame it records, and every charging-session update it applies, to the
// monitors of the other accounts that hold the vehicle (the followers). A follower's monitor runs the same recorder on those frames
// with its own stores, settings, hooks and live-state key: its own rows, its own home rate and home, its own notifications. Nothing
// is copied between accounts after the fact, and a follower asks Rivian nothing about the vehicle: the one subscription stays one.
//
// A follower records the vehicle only while its own Rivian account lists it (the vehicles list its monitor already refreshes once
// a day, one account-level call): a sold truck stops recording for the seller at the next refresh, and a follower whose list was
// never read does not record until it is.

// feedItem is one thing the streaming monitor hands its followers: a recorded frame (lifecycle false for the REST cache fill that
// records a sample only), or a charging-session update.
type feedItem struct {
	st        State
	lifecycle bool
	sess      *LiveSession
}

// feedBuffer is how many items a follower may fall behind before items are dropped: about 30 minutes of driving at one frame a
// second. A follower only writes to Postgres, so it keeps up unless the database stalls; a drop is logged.
const feedBuffer = 2048

// feedSub is one follower's queue on the streaming monitor.
type feedSub struct {
	ch      chan feedItem
	dropped atomic.Int64
}

// feedHub holds a streaming monitor's followers per vehicle.
type feedHub struct {
	mu   sync.RWMutex
	n    atomic.Int64 // followers across all vehicles: the hot path checks it without the lock
	subs map[string]map[*feedSub]struct{}
}

func (h *feedHub) subscribe(vehicleID string) *feedSub {
	s := &feedSub{ch: make(chan feedItem, feedBuffer)}
	h.mu.Lock()
	if h.subs == nil {
		h.subs = map[string]map[*feedSub]struct{}{}
	}
	if h.subs[vehicleID] == nil {
		h.subs[vehicleID] = map[*feedSub]struct{}{}
	}
	h.subs[vehicleID][s] = struct{}{}
	h.n.Add(1)
	h.mu.Unlock()
	return s
}

func (h *feedHub) unsubscribe(vehicleID string, s *feedSub) {
	h.mu.Lock()
	if set := h.subs[vehicleID]; set != nil {
		if _, ok := set[s]; ok {
			delete(set, s)
			h.n.Add(-1)
		}
		if len(set) == 0 {
			delete(h.subs, vehicleID)
		}
	}
	h.mu.Unlock()
}

// publish hands it to every follower of vehicleID without blocking: a full queue drops the item.
func (h *feedHub) publish(vehicleID string, it feedItem) {
	if h.n.Load() == 0 {
		return
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for s := range h.subs[vehicleID] {
		select {
		case s.ch <- it:
		default:
			s.dropped.Add(1)
		}
	}
}

// followers is how many monitors follow vehicleID here.
func (h *feedHub) followers(vehicleID string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.subs[vehicleID])
}

// cloneFeedState copies a frame for a follower: the follower's recorder and cache own their copy, so nothing the follower does can
// change the streaming monitor's state, or the other way round.
func cloneFeedState(st *State) State {
	cp := *st
	cp.ReplaySession = nil
	if st.ChargingSchedules != nil {
		cp.ChargingSchedules = append([]ChargingSchedule(nil), st.ChargingSchedules...)
	}
	if st.VehicleStateFrameAt != nil {
		t := *st.VehicleStateFrameAt
		cp.VehicleStateFrameAt = &t
	}
	if st.OtaInstallPercent != nil {
		p := *st.OtaInstallPercent
		cp.OtaInstallPercent = &p
	}
	return cp
}

// publishFrame hands a frame the recorder is about to record to the vehicle's followers. Only a monitor that streams the vehicle
// itself has followers; on a follower the hub is empty and this costs one atomic load.
func (m *StateMonitor) publishFrame(vehicleID string, curr *State, lifecycle bool) {
	if curr == nil || m.feeds.n.Load() == 0 {
		return
	}
	m.feeds.publish(vehicleID, feedItem{st: cloneFeedState(curr), lifecycle: lifecycle})
}

// publishSession hands a charging-session update, as it arrived, to the vehicle's followers; each merges it into its own last
// session as the streaming monitor does.
func (m *StateMonitor) publishSession(vehicleID string, sess *LiveSession) {
	if sess == nil || m.feeds.n.Load() == 0 {
		return
	}
	cp := *sess
	m.feeds.publish(vehicleID, feedItem{sess: &cp})
}

// Fed reports whether this monitor records vehicleID from another monitor's stream (it is a follower for it).
func (m *StateMonitor) Fed(vehicleID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.fed[vehicleID]
}

// fedVehicles lists the vehicles this monitor records from another monitor's stream.
func (m *StateMonitor) fedVehicles() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, 0, len(m.fed))
	for vid, on := range m.fed {
		if on {
			out = append(out, vid)
		}
	}
	return out
}

// ownVehicles lists the vehicles this monitor streams on its own subscription (not fed from another account's).
func (m *StateMonitor) ownVehicles() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, 0, len(m.active))
	for vid := range m.active {
		if !m.fed[vid] {
			out = append(out, vid)
		}
	}
	return out
}

// Follows reports whether FeedShared found this account following vehicleID (another account on this pod streams it).
func (m *StateMonitor) Follows(vehicleID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.follower[vehicleID]
}

// noteFollower marks vehicleID as one this account follows. It stays marked: the mark only matters while the account has no
// subscription of its own to the vehicle, and a live run lifts it (Follows && liveRun == nil).
func (m *StateMonitor) noteFollower(vehicleID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.follower == nil {
		m.follower = map[string]bool{}
	}
	m.follower[vehicleID] = true
}

// StopFed ends this monitor's fed run of vehicleID, and nothing else: a live run that replaced it in the meantime is left alone.
func (m *StateMonitor) StopFed(vehicleID string) bool {
	m.mu.Lock()
	if !m.fed[vehicleID] {
		m.mu.Unlock()
		return false
	}
	m.mu.Unlock()
	return m.unsubscribeIf(vehicleID, func() bool { return m.fed[vehicleID] })
}

// liveRun is the context of this monitor's own (not fed) subscription to vehicleID, or nil when it has none.
func (m *StateMonitor) liveRun(vehicleID string) context.Context {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.fed[vehicleID] {
		return nil
	}
	if _, ok := m.active[vehicleID]; !ok {
		return nil
	}
	return m.activeCtx[vehicleID]
}

// listingMaxAge is how long a successful read of the account's vehicles list counts. It is read again once vehicleInfoMaxAge
// has passed and retried every feedListingRetry while that fails; a list older than this is unknown again, so an account whose
// reads keep failing (Rivian errors, our own call budget) stops recording instead of trusting a list that may predate a sale.
var listingMaxAge = vehicleInfoMaxAge + 2*time.Hour

// Listing is what this account's Rivian vehicles list said about vehicleID at its last successful read: known is false until a
// read succeeded on this monitor, and again once that read is older than listingMaxAge.
func (m *StateMonitor) Listing(vehicleID string) (listed, known bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.listedAt.IsZero() || m.clock().Sub(m.listedAt) > listingMaxAge {
		return false, false
	}
	return m.listed[vehicleID], true
}

// noteListedLocked records the account's vehicles list just read from Rivian. m.mu must be held.
func (m *StateMonitor) noteListedLocked(vehicles []Vehicle) {
	m.listed = make(map[string]bool, len(vehicles))
	for _, v := range vehicles {
		if v.ID != "" {
			m.listed[v.ID] = true
		}
	}
	m.listedAt = m.clock()
}

// feedListingRetry is how often a follower whose vehicles list has not been read yet asks for it again; refreshVehicleInfoIfStale
// makes the call only when no read succeeded within vehicleInfoMaxAge, so once the list is known this costs nothing.
var feedListingRetry = newTunable(time.Minute)

// EnsureFed makes this monitor record vehicleID from src's stream, which runs as long as srcRun (src's own subscription) does. It is
// a no-op when this monitor already runs vehicleID, fed or its own. Returns whether a fed run was started.
func (m *StateMonitor) EnsureFed(vehicleID string, src *StateMonitor, srcRun context.Context) bool {
	if src == nil || src == m || srcRun == nil || srcRun.Err() != nil {
		return false
	}
	m.mu.Lock()
	if _, exists := m.active[vehicleID]; exists || m.parent == nil {
		m.mu.Unlock()
		return false
	}
	ctx, cancel := context.WithCancel(m.parent)
	m.active[vehicleID] = cancel
	if m.activeCtx != nil {
		m.activeCtx[vehicleID] = ctx
	}
	if m.fed == nil {
		m.fed = map[string]bool{}
	}
	m.fed[vehicleID] = true
	m.mu.Unlock()
	go m.runFeed(ctx, cancel, vehicleID, src, srcRun)
	return true
}

// runFeed is run() for a follower: frames come from src instead of a Rivian subscription and drive this monitor's recorder exactly
// as src's own frames drive src's. It ends when ctx is cancelled (Unsubscribe, a live run replacing it), when src's subscription
// ends, or when this account's vehicles list no longer has the vehicle.
func (m *StateMonitor) runFeed(ctx context.Context, cancel context.CancelFunc, vehicleID string, src *StateMonitor, srcRun context.Context) {
	// Deferred in this order, they run cancel first: a feed that ends on its own (src's subscription ended, the vehicle left the
	// list) is then forgotten by releaseActive like a cancelled run, and the next feed or live run rehydrates from the shared
	// snapshot. Whatever the write throttle holds is written first.
	defer m.releaseActive(ctx, vehicleID)
	defer cancel()
	defer func() {
		fctx, fcancel := flushContext()
		m.flushVehicle(fctx, vehicleID)
		fcancel()
	}()
	// The stored vehicle info (pack size) before the first frame is recorded, as run() does. No Rivian call.
	m.hydrateVehicleInfo(ctx)
	if !m.awaitListed(ctx, vehicleID, srcRun) {
		return
	}
	sub := src.feeds.subscribe(vehicleID)
	defer src.feeds.unsubscribe(vehicleID, sub)
	m.logger.Info("shared vehicle: recording from the streaming account's subscription", "vehicle", vehicleID)

	pubCtx, cancelPub := context.WithCancel(ctx)
	defer cancelPub()
	go m.liveStatePublisher(pubCtx, vehicleID)

	// The streaming monitor's current state seeds the cache, so /api/state has a full frame before the next push.
	if st, _ := src.Latest(vehicleID); st != nil {
		cp := cloneFeedState(st)
		m.mu.Lock()
		if m.cache[vehicleID] == nil {
			m.putCacheLocked(vehicleID, &cp)
			m.stamp[vehicleID] = m.clock()
		}
		m.mu.Unlock()
	}

	check := time.NewTicker(feedListingRetry.Load())
	defer check.Stop()
	var reported int64
	for {
		select {
		case <-ctx.Done():
			return
		case <-srcRun.Done():
			return
		case <-check.C:
			if d := sub.dropped.Load(); d > reported {
				m.logger.Warn("shared vehicle: follower fell behind, frames dropped", "vehicle", vehicleID, "dropped", d-reported)
				reported = d
			}
			m.refreshListing(ctx, vehicleID)
			switch listed, known := m.Listing(vehicleID); {
			case !known:
				m.logger.Warn("shared vehicle: this account's Rivian list could not be read for too long; stop recording until it is", "vehicle", vehicleID)
				return
			case !listed:
				m.logger.Info("shared vehicle: this account's Rivian list no longer has the vehicle; stop recording it", "vehicle", vehicleID)
				return
			}
		case it := <-sub.ch:
			m.applyFeedItem(ctx, vehicleID, it)
		}
	}
}

// applyFeedItem records one item from the streaming monitor as if it had arrived on this monitor's own subscription.
func (m *StateMonitor) applyFeedItem(ctx context.Context, vehicleID string, it feedItem) {
	if it.sess != nil {
		s := *it.sess
		m.applyLiveSession(ctx, vehicleID, &s)
		return
	}
	cur := it.st
	cur.VehicleID = vehicleID
	m.mu.Lock()
	prev := m.cache[vehicleID]
	m.putCacheLocked(vehicleID, &cur)
	m.stamp[vehicleID] = m.clock()
	if it.lifecycle {
		// A pushed frame, not the REST cache fill: what /api/state reports as the last frame time.
		m.noteVehicleStateFrameLocked(vehicleID)
	}
	m.mu.Unlock()
	if it.lifecycle {
		m.record(ctx, vehicleID, prev, &cur)
	} else {
		m.recordSampleOnly(ctx, vehicleID, prev, &cur)
	}
}

// awaitListed waits until this account's vehicles list has been read and reports whether it has the vehicle. It asks for the list
// (at most once a day once it succeeded) and retries a failed read every feedListingRetry.
func (m *StateMonitor) awaitListed(ctx context.Context, vehicleID string, srcRun context.Context) bool {
	for {
		if listed, known := m.Listing(vehicleID); known {
			if !listed {
				m.logger.Debug("shared vehicle: this account's Rivian list does not have the vehicle; not recording it", "vehicle", vehicleID)
			}
			return listed
		}
		m.refreshListing(ctx, vehicleID)
		t := time.NewTimer(feedListingRetry.Load())
		select {
		case <-ctx.Done():
			t.Stop()
			return false
		case <-srcRun.Done():
			t.Stop()
			return false
		case <-t.C:
		}
	}
}

// refreshListing reads this account's vehicles list when it is due (refreshVehicleInfoIfStale: one account-level call a day, the
// same one a subscription start makes), under the group's permit like any Rivian call of a subscription.
func (m *StateMonitor) refreshListing(ctx context.Context, vehicleID string) {
	if m.client == nil {
		return
	}
	pctx, ok := m.permitCtx(ctx, vehicleID, CallSiteStart, false)
	if !ok {
		return
	}
	m.refreshVehicleInfoIfStale(pctx)
}
