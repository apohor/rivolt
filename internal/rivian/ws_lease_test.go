package rivian

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// An open stream is closed within a tick of the site losing the lease, and its subscribers see ErrLeaseLost.
func TestOpenStreamIsCutWhenTheLeaseIsLost(t *testing.T) {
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
		<-ctx.Done()
	}))
	defer srv.Close()
	var held atomic.Bool
	held.Store(true)
	c := NewLive().WithStreamLease(held.Load)
	c.userSessionToken = "u"
	c.wsEndpointOverride = "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	m, err := c.acquireMux(ctx)
	if err != nil {
		t.Fatal(err)
	}
	closed := func() (bool, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.shutdown, m.err
	}
	time.Sleep(1500 * time.Millisecond)
	if sh, _ := closed(); sh {
		t.Fatal("closed while the lease was held")
	}
	held.Store(false)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if sh, _ := closed(); sh {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	sh, got := closed()
	if !sh {
		t.Fatal("stream still open 3 s after the lease was lost")
	}
	if !errors.Is(got, ErrLeaseLost) {
		t.Errorf("mux error = %v, want ErrLeaseLost", got)
	}
}

// A refused gate never reaches the breaker: the lease is checked in checkUpstream, ahead of it.
func TestLeaseRefusalIsNotABreakerFailure(t *testing.T) {
	c := NewLive().WithUpstreamGate(func(context.Context) error { return errors.New("not held") })
	if err := c.checkUpstream(context.Background()); err == nil {
		t.Fatal("gate error swallowed")
	}
}
