package rivian

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
)

type moves struct {
	mu  sync.Mutex
	log []bool
}

func (m *moves) add(_ string, refused bool) {
	m.mu.Lock()
	m.log = append(m.log, refused)
	m.mu.Unlock()
}
func (m *moves) get() []bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]bool(nil), m.log...)
}

func forbidden() error { return &wsTextError{kind: "ws subscription error", code: "FORBIDDEN"} }

func TestRefusedEntersAfterNOnBothSubscriptions(t *testing.T) {
	var tr accessTracker
	var mv moves
	tr.setObserver(mv.add)
	for i := 0; i < RefusedAttempts; i++ {
		tr.noteEnd("veh-1", opVehicleState, forbidden())
	}
	if tr.isRefused("veh-1") {
		t.Fatal("VehicleState alone must not refuse the vehicle")
	}
	for i := 0; i < RefusedAttempts-1; i++ {
		tr.noteEnd("veh-1", opParallax, forbidden())
	}
	if tr.isRefused("veh-1") {
		t.Fatalf("refused after %d Parallax attempts, want %d", RefusedAttempts-1, RefusedAttempts)
	}
	tr.noteEnd("veh-1", opParallax, forbidden())
	if !tr.isRefused("veh-1") {
		t.Fatal("not refused after N attempts on both")
	}
	tr.noteEnd("veh-1", opParallax, forbidden()) // more of the same does not announce twice
	if got := mv.get(); len(got) != 1 || !got[0] {
		t.Fatalf("moves = %v, want one enter", got)
	}
}

func TestRefusedNotEnteredByOtherErrors(t *testing.T) {
	for _, code := range []string{"UNAUTHENTICATED", "RATE_LIMIT", "INTERNAL_SERVER_ERROR", ""} {
		var tr accessTracker
		err := &wsTextError{kind: "ws subscription error", code: code}
		for i := 0; i < 3*RefusedAttempts; i++ {
			tr.noteEnd("v", opVehicleState, err)
			tr.noteEnd("v", opParallax, err)
		}
		if tr.isRefused("v") {
			t.Errorf("code %q refused the vehicle", code)
		}
	}
	// A close code 4420 and a plain transport error are not FORBIDDEN either.
	var tr accessTracker
	for i := 0; i < 3*RefusedAttempts; i++ {
		tr.noteEnd("v", opVehicleState, websocket.CloseError{Code: 4420})
		tr.noteEnd("v", opParallax, errors.New("boom"))
	}
	if tr.isRefused("v") {
		t.Error("close 4420 / transport error refused the vehicle")
	}
}

func TestRefusedNeedsConsecutiveAttempts(t *testing.T) {
	var tr accessTracker
	for i := 0; i < RefusedAttempts-1; i++ {
		tr.noteEnd("v", opVehicleState, forbidden())
		tr.noteEnd("v", opParallax, forbidden())
	}
	tr.noteEnd("v", opVehicleState, &wsTextError{code: "RATE_LIMIT"}) // breaks the run
	tr.noteEnd("v", opVehicleState, forbidden())
	tr.noteEnd("v", opParallax, forbidden())
	if tr.isRefused("v") {
		t.Fatal("a run broken by another error still counted")
	}
}

func TestRefusedClearsOnFrame(t *testing.T) {
	var tr accessTracker
	var mv moves
	tr.setObserver(mv.add)
	for i := 0; i < RefusedAttempts; i++ {
		tr.noteEnd("v", opVehicleState, forbidden())
		tr.noteEnd("v", opParallax, forbidden())
	}
	tr.noteFrame("v")
	if tr.isRefused("v") {
		t.Fatal("still refused after a frame")
	}
	if got := mv.get(); len(got) != 2 || !got[0] || got[1] {
		t.Fatalf("moves = %v, want enter then leave", got)
	}
	tr.noteFrame("v") // a frame on a vehicle that was never refused announces nothing
	if len(mv.get()) != 2 {
		t.Fatal("a frame announced a change on a healthy vehicle")
	}
}

func TestRefusedFromRealSubscriptionPath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"graphql-transport-ws"}})
		if err != nil {
			return
		}
		ctx := r.Context()
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"connection_ack"}`))
		_, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		var f struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(data, &f)
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"next","id":"`+f.ID+`","payload":{"errors":[{"message":"x","extensions":{"code":"FORBIDDEN"}}]}}`))
		<-ctx.Done()
	}))
	defer srv.Close()
	c := NewLive()
	c.userSessionToken = "u"
	c.wsEndpointOverride = "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := c.runSubscription(ctx, "v", "u", func(*State) {}); err == nil {
		t.Fatal("want the VehicleState error")
	}
	if err := c.runParallaxChargingSubscription(ctx, "v", "u", func(*LiveSession) {}); err == nil {
		t.Fatal("want the Parallax error")
	}
	c.access.mu.Lock()
	got := c.access.counts["v"]
	c.access.mu.Unlock()
	if got.vs != 1 || got.px != 1 {
		t.Fatalf("counts after one FORBIDDEN end on each = %+v, want 1 and 1", got)
	}
}

func newPod(store LiveStateStore) *StateMonitor {
	m := NewStateMonitor(NewLive(), nil)
	m.SetLiveStateStore(store)
	return m
}

type countObs struct {
	mu sync.Mutex
	n  int
}

func (c *countObs) OnSleepEnded(string, time.Duration, bool) {}
func (c *countObs) OnAccessRefused(d int)                    { c.mu.Lock(); c.n += d; c.mu.Unlock() }

// The owner publishes the mark, a peer replica reads it, the first frame clears it for everyone, and a pod that takes the truck over starts
// refused.
func TestRefusedSharedAcrossReplicasAndHandOff(t *testing.T) {
	store := newMemLiveStateStore()
	ctx := context.Background()
	owner, peer := newPod(store), newPod(store)
	obs := &countObs{}
	owner.sleepObserver = obs
	owner.mu.Lock()
	owner.active = map[string]context.CancelFunc{"v": func() {}}
	owner.mu.Unlock()

	for i := 0; i < RefusedAttempts; i++ {
		owner.client.access.noteEnd("v", opVehicleState, forbidden())
		owner.client.access.noteEnd("v", opParallax, forbidden())
	}
	if !owner.AccessRefused(ctx, "v") {
		t.Fatal("owner does not report refused")
	}
	if !peer.AccessRefused(ctx, "v") {
		t.Fatal("a replica that does not own the vehicle cannot see the mark")
	}
	if obs.n != 1 {
		t.Fatalf("gauge = %d, want 1", obs.n)
	}

	// Hand-off: the owner stops, a new pod takes the vehicle and seeds from the store.
	owner.forgetAccess("v")
	if obs.n != 0 {
		t.Fatalf("gauge after the owner let go = %d, want 0", obs.n)
	}
	next := newPod(store)
	next.mu.Lock()
	next.active = map[string]context.CancelFunc{"v": func() {}}
	next.mu.Unlock()
	next.seedAccessRefused(ctx, "v")
	if !next.AccessRefused(ctx, "v") {
		t.Fatal("the new owner does not start refused")
	}

	// The first real frame on the new owner clears it for every replica.
	next.client.access.noteFrame("v")
	if next.AccessRefused(ctx, "v") || peer.AccessRefused(ctx, "v") {
		t.Fatal("still refused after a frame")
	}
}

func TestRefusedNotSetByUnrelatedErrorsOnMonitor(t *testing.T) {
	store := newMemLiveStateStore()
	m := newPod(store)
	for i := 0; i < 3*RefusedAttempts; i++ {
		m.client.access.noteEnd("v", opVehicleState, &wsTextError{code: "UNAUTHENTICATED"})
		m.client.access.noteEnd("v", opParallax, &wsTextError{code: "RATE_LIMIT"})
	}
	if m.AccessRefused(context.Background(), "v") {
		t.Fatal("refused by unrelated errors")
	}
}

// The api role runs no monitors: a pod with none answers from the shared store the owner pod wrote.
func TestRegistryAnswersFromStoreWithoutAMonitor(t *testing.T) {
	store := newMemLiveStateStore()
	uid := uuid.New()
	apiPod := &MonitorRegistry{liveStateStore: func(uuid.UUID) LiveStateStore { return store }}
	ctx := context.Background()
	if apiPod.AccessRefused(ctx, uid, "v") {
		t.Fatal("refused with no mark")
	}
	owner := newPod(store)
	owner.mu.Lock()
	owner.active = map[string]context.CancelFunc{"v": func() {}}
	owner.mu.Unlock()
	for i := 0; i < RefusedAttempts; i++ {
		owner.client.access.noteEnd("v", opVehicleState, forbidden())
		owner.client.access.noteEnd("v", opParallax, forbidden())
	}
	if !apiPod.AccessRefused(ctx, uid, "v") {
		t.Fatal("a pod without a monitor does not see the owner's mark")
	}
	owner.client.access.noteFrame("v")
	if apiPod.AccessRefused(ctx, uid, "v") {
		t.Fatal("still refused after the owner saw a frame")
	}
	var none *MonitorRegistry
	if none.AccessRefused(ctx, uid, "v") {
		t.Fatal("nil registry refused")
	}
}

// A vehicle with no Parallax subscription has one live feed. It is refused after N consecutive FORBIDDEN endings of VehicleState alone, and
// the other rules still hold for it: any other ending resets the count, a frame clears the mark.
func TestRefusedWithoutParallaxNeedsOnlyVehicleState(t *testing.T) {
	var tr accessTracker
	var mv moves
	tr.setObserver(mv.add)
	tr.setParallax("veh-np", false)
	for i := 0; i < RefusedAttempts-1; i++ {
		tr.noteEnd("veh-np", opVehicleState, forbidden())
	}
	if tr.isRefused("veh-np") {
		t.Fatalf("refused after %d attempts, want %d", RefusedAttempts-1, RefusedAttempts)
	}
	tr.noteEnd("veh-np", opVehicleState, &wsTextError{kind: "ws subscription error", code: "INTERNAL_SERVER_ERROR"})
	tr.noteEnd("veh-np", opVehicleState, forbidden())
	if tr.isRefused("veh-np") {
		t.Fatal("a non-FORBIDDEN ending in between must reset the count")
	}
	tr.noteEnd("veh-np", opVehicleState, forbidden())
	tr.noteEnd("veh-np", opVehicleState, forbidden())
	if !tr.isRefused("veh-np") {
		t.Fatal("not refused after N consecutive VehicleState FORBIDDEN with no Parallax subscription")
	}
	if got := mv.get(); len(got) != 1 || !got[0] {
		t.Fatalf("moves = %v, want one enter", got)
	}
	tr.noteFrame("veh-np")
	if tr.isRefused("veh-np") {
		t.Fatal("a frame must clear it")
	}
}

// A vehicle that has a Parallax subscription (or whose probe has not answered) still needs both feeds.
func TestRefusedWithParallaxStillNeedsBoth(t *testing.T) {
	var tr accessTracker
	tr.setParallax("veh-p", true)
	for i := 0; i < RefusedAttempts+2; i++ {
		tr.noteEnd("veh-p", opVehicleState, forbidden())
	}
	if tr.isRefused("veh-p") {
		t.Fatal("VehicleState alone refused a vehicle that has Parallax")
	}
	// The probe later finds no Parallax: the count already there decides on the next ending.
	tr.setParallax("veh-p", false)
	tr.noteEnd("veh-p", opVehicleState, forbidden())
	if !tr.isRefused("veh-p") {
		t.Fatal("not refused once the vehicle is known to have no Parallax")
	}
}
