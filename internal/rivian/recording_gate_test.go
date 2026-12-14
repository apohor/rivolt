package rivian

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// A paused account causes no request to Rivian: GraphQL calls and the charging probe are refused before anything is sent, a sign-in leg
// (holder marker) still goes out, and lifting the pause lets calls through again.
func TestRecordingGate_PausedAccountSendsNothing(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{}}`))
	}))
	defer srv.Close()

	var allowed atomic.Bool
	c := NewLive().WithRecordingGate(func(context.Context) bool { return allowed.Load() })
	c.endpoint = srv.URL + "/gateway"
	c.chargingEndpoint = srv.URL + "/charging"
	req := graphQLRequest{OperationName: "getUserInfo", Query: "query getUserInfo { currentUser { id } }"}

	_, err := doGraphQLAt[map[string]any](context.Background(), c, c.endpoint, req, nil)
	if !errors.Is(err, ErrRecordingPaused) {
		t.Fatalf("paused graphql call: %v", err)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("a paused account sent %d requests", n)
	}

	if err := c.checkRecording(WithCallPermit(context.Background(), HolderLogin)); err != nil {
		t.Fatalf("sign-in must not be held back: %v", err)
	}
	if err := c.checkRecording(WithCallPermit(context.Background(), HolderMonitor)); !errors.Is(err, ErrRecordingPaused) {
		t.Fatalf("a monitor permit must not bypass the pause: %v", err)
	}

	allowed.Store(true)
	if _, err := doGraphQLAt[map[string]any](context.Background(), c, c.endpoint, req, nil); errors.Is(err, ErrRecordingPaused) {
		t.Fatalf("after the pause lifted: %v", err)
	}
	if hits.Load() == 0 {
		t.Fatal("the call after the pause lifted never went out")
	}
}

func TestRecordingGate_NoGateIsUnchanged(t *testing.T) {
	c := NewLive()
	if err := c.checkRecording(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Resuming with a session that expired while the account was paused: the pause held every request back, and the first request after the pause
// lifts reaches Rivian, is rejected, and raises the ordinary re-auth flag (what a user sees as "reconnect your Rivian account").
func TestRecordingGate_ResumeWithExpiredSessionRaisesReauth(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"errors":[{"message":"session expired"}]}`))
	}))
	defer srv.Close()

	var allowed atomic.Bool
	var raised atomic.Int32
	c := NewLive().WithRecordingGate(func(context.Context) bool { return allowed.Load() })
	c.endpoint = srv.URL + "/gateway"
	c.WithReauthSink(func(context.Context, string) { raised.Add(1) })
	c.Restore(Session{UserSessionToken: "old", AppSessionToken: "a", CSRFToken: "c"})
	req := graphQLRequest{OperationName: "getUserInfo", Query: "query getUserInfo { currentUser { id } }"}

	if _, err := doGraphQLAt[map[string]any](context.Background(), c, c.endpoint, req, nil); !errors.Is(err, ErrRecordingPaused) {
		t.Fatalf("paused: %v", err)
	}
	if hits.Load() != 0 || raised.Load() != 0 {
		t.Fatalf("paused account: %d requests, %d re-auth raises", hits.Load(), raised.Load())
	}
	allowed.Store(true)
	_, _ = doGraphQLAt[map[string]any](context.Background(), c, c.endpoint, req, nil)
	if hits.Load() == 0 {
		t.Fatal("no request after the pause lifted")
	}
	if needs, _ := c.NeedsReauth(); !needs {
		t.Fatal("an expired session after resume did not raise needs_reauth")
	}
}

// Every path to Rivian is held back for a paused account, not only the GraphQL one: a WebSocket subscribe (even where a socket is already open)
// and the charging probe.
func TestRecordingGate_CoversSubscribeAndProbe(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	c := NewLive().WithRecordingGate(func(context.Context) bool { return false })
	c.endpoint = srv.URL + "/gateway"
	c.chargingEndpoint = srv.URL + "/charging"
	c.Restore(Session{UserSessionToken: "u", AppSessionToken: "a", CSRFToken: "c"})
	// An open, healthy socket exists: the reuse path must not skip the gate.
	c.mux = &wsMux{readyCh: make(chan struct{}), doneCh: make(chan struct{}), subs: map[string]*wsSub{}, refs: 1}
	close(c.mux.readyCh)
	if _, err := c.acquireMux(context.Background()); !errors.Is(err, ErrRecordingPaused) {
		t.Fatalf("subscribe on an open socket: %v", err)
	}
	c.mux = nil
	if _, err := c.acquireMux(context.Background()); !errors.Is(err, ErrRecordingPaused) {
		t.Fatalf("subscribe: %v", err)
	}
	if _, err := c.ChargingFieldProbe(context.Background(), "f", "v"); !errors.Is(err, ErrRecordingPaused) {
		t.Fatalf("probe: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("%d requests sent", hits.Load())
	}
	if got := Describe(ErrRecordingPaused); got != ErrRecordingPaused.Error() {
		t.Fatalf("Describe = %q", got)
	}
}
