package rivian

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Rivian's per-connection TTL close (4420) after a healthy session reopens with no wait, as its app does; everything else keeps the staircase.
func TestBackoffNextAfterTTLClose(t *testing.T) {
	ttl := fmt.Errorf("ws read: %w", websocket.CloseError{Code: 4420, Reason: "Connection TTL expired"})
	other := fmt.Errorf("ws read: %w", websocket.CloseError{Code: websocket.StatusTryAgainLater, Reason: "slow down"})
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	// The flag is a parameter here: monitors left running by other tests read the package variable, so this test never writes it.
	fast := true
	run := func(err error, lived time.Duration, attempt int) (time.Duration, int) {
		b := reconnectBackoff{attempt: attempt}
		b.now = func() time.Time { return at }
		b.start()
		at = at.Add(lived)
		return b.nextAfterWith(err, fast), b.attempt
	}
	if w, a := run(ttl, 3*time.Minute, 4); w != 0 || a != 0 {
		t.Errorf("4420 after 3 min: wait %v attempt %d, want 0 and 0", w, a)
	}
	if w, _ := run(ttl, 5*time.Second, 0); w < time.Second {
		t.Errorf("4420 after 5 s waited %v, want the normal step (>= 1 s): a server that closes at once must not make a hot loop", w)
	}
	if w, _ := run(other, 3*time.Minute, 4); w < time.Second {
		t.Errorf("a 1013 after 3 min waited %v, want the normal wait", w)
	}
	if w, _ := run(nil, 3*time.Minute, 0); w < time.Second {
		t.Errorf("a nil error waited %v", w)
	}
	fast = false
	if w, _ := run(ttl, 3*time.Minute, 0); w < time.Second {
		t.Errorf("flag off: a healthy 4420 waited %v, want the normal step", w)
	}
	if !isTTLClose(ttl) || isTTLClose(other) || isTTLClose(nil) {
		t.Error("isTTLClose misclassifies")
	}
}

// A graphql-ws ping is answered with a pong and counted.
func TestMuxAnswersPingWithPong(t *testing.T) {
	var pings int32
	SetWSPingObserver(func() { atomic.AddInt32(&pings, 1) })
	defer SetWSPingObserver(nil)
	gotPong := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"graphql-transport-ws"}})
		if err != nil {
			return
		}
		ctx := r.Context()
		if _, _, err := c.Read(ctx); err != nil { // connection_init
			return
		}
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"connection_ack"}`))
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"ping"}`))
		_, data, err := c.Read(ctx)
		if err == nil {
			gotPong <- string(data)
		}
		_ = c.Close(websocket.StatusNormalClosure, "")
	}))
	defer srv.Close()
	c := NewLive()
	c.userSessionToken = "u"
	c.wsEndpointOverride = "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.acquireMux(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-gotPong:
		if !strings.Contains(m, `"pong"`) {
			t.Errorf("server read %q, want a pong", m)
		}
	case <-ctx.Done():
		t.Fatal("no pong within 5 s")
	}
	if atomic.LoadInt32(&pings) != 1 {
		t.Errorf("pings counted = %d, want 1", pings)
	}
}
