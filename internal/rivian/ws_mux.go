package rivian

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
)

// wsMux owns a single shared WS connection to Rivian's subscription
// gateway and demultiplexes incoming frames by subscription id.
// Multiple concurrent Subscribe* calls on one LiveClient share the
// single connection — Rivian's gateway rejects concurrent connections
// from the same session token, so multiplexing is required for any
// scenario with more than one active subscription (e.g. VehicleState
// + ChargingSession + Parallax running in parallel during charging).
//
// Lifecycle: the mux is created on demand by LiveClient.acquireMux
// and torn down when the last subscription releases it (ref count
// hits zero) or when the connection fails. Failure kicks every
// active subscription with errCh so their outer retry loops
// reconnect, which produces a new mux.
type wsMux struct {
	// Immutable after construction.
	readyCh chan struct{} // closed once connection_ack is received.
	doneCh  chan struct{} // closed when the receiver goroutine exits

	// Write side — serialise all writes to the conn via writeMu.
	writeMu sync.Mutex
	conn    *websocket.Conn

	// onClose hears how the connection ended (the close code, -1 for no close frame): the client counts it.
	onClose func(code websocket.StatusCode, err error)

	// Mutable state.
	mu       sync.Mutex
	subs     map[string]*wsSub // id → active sub
	refs     int               // number of live subscribe() holders (drives close)
	shutdown bool              // true once close() has been called
	err      error             // terminal error that killed the mux
}

// wsSub is a registered subscription. The mux fans incoming "next"
// payloads to framesCh and terminal error/complete signals to errCh.
// errCh receives at most one value, then is closed.
type wsSub struct {
	id       string
	framesCh chan json.RawMessage
	errCh    chan error
}

// acquireMux returns a connected mux ready to subscribe on. If one
// already exists and is healthy, it's reused with refs++. Otherwise
// a new connection is dialled, connection_init is sent, and the
// caller blocks until connection_ack arrives or auth/dial fails.
//
// Each successful acquireMux MUST be paired with a releaseMux, which
// decrements refs and closes the WS when the last holder leaves.
func (c *LiveClient) acquireMux(ctx context.Context) (*wsMux, error) {
	if err := c.checkUpstream(ctx); err != nil {
		return nil, err
	}
	// Before muxMu and before the open-socket reuse below: the database read must not hold up the account's other subscriptions, and a
	// subscribe on an already open socket is a request too.
	if err := c.checkRecording(ctx); err != nil {
		return nil, err
	}
	c.mu.Lock()
	userTok := c.userSessionToken
	c.mu.Unlock()
	if userTok == "" {
		return nil, ErrNotAuthenticated
	}

	c.muxMu.Lock()
	// Reuse existing mux if it hasn't been torn down. A mux that
	// hit a terminal error will have shutdown=true; we discard it
	// and dial a fresh one.
	if c.mux != nil {
		c.mux.mu.Lock()
		if !c.mux.shutdown && c.mux.err == nil {
			c.mux.refs++
			c.mux.mu.Unlock()
			mux := c.mux
			c.muxMu.Unlock()
			// Wait for ack if we hit a mux whose ack hasn't landed
			// yet (another goroutine is racing with us).
			if err := mux.waitReady(ctx); err != nil {
				c.releaseMux(mux)
				return nil, err
			}
			return mux, nil
		}
		c.mux.mu.Unlock()
		c.mux = nil
	}

	// Dial a fresh connection. Holding muxMu across the dial means
	// concurrent acquireMux callers queue behind us — simpler than
	// a "connecting" phase and the dial is fast on success.
	mux := &wsMux{
		readyCh: make(chan struct{}),
		doneCh:  make(chan struct{}),
		subs:    map[string]*wsSub{},
		refs:    1,
	}
	// Bounded: a blackholed dial would otherwise sit here holding muxMu, and with
	// it every subscription of this user, until the OS gave up (minutes).
	if err := checkPermit(ctx, "ws_dial"); err != nil {
		c.muxMu.Unlock()
		return nil, err
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, wsDialTimeout.Load())
	conn, dialResp, err := websocket.Dial(dialCtx, c.wsURL(), c.wsDialOptions())
	cancelDial()
	if err != nil {
		c.muxMu.Unlock()
		c.reportWS(ctx, err)
		de := &wsDialError{cause: err}
		if dialResp != nil {
			de.status = dialResp.StatusCode
		}
		return nil, de
	}
	conn.SetReadLimit(1 << 20)
	mux.conn = conn
	mux.onClose = c.noteWSClose

	initFrame := map[string]any{
		"type": "connection_init",
		"payload": map[string]any{
			"client-name":    c.clientName,
			"client-version": apolloClientVersion,
			"dc-cid":         "m-ios-" + uuid.NewString(),
			"u-sess":         userTok,
		},
	}
	initCtx, cancelInit := context.WithTimeout(ctx, wsInitWriteTimeout)
	err = mux.writeJSON(initCtx, initFrame)
	cancelInit()
	if err != nil {
		conn.Close(websocket.StatusInternalError, "init failed") //nolint:errcheck
		c.muxMu.Unlock()
		c.reportWS(ctx, err)
		return nil, fmt.Errorf("ws init: %w", err)
	}

	// Receiver dispatches all frames for this connection. It runs
	// until the connection dies or the mux is closed.
	go mux.receive()
	if c.streamHeld != nil {
		go mux.watchLease(c.streamHeld)
	}

	c.mux = mux
	c.muxMu.Unlock()

	if err := mux.waitReady(ctx); err != nil {
		c.releaseMux(mux)
		c.reportWS(ctx, err)
		return nil, err
	}
	// The gateway acknowledged the connection: that is a successful call as far as
	// the breaker goes (it closes a half-open one).
	c.reportWS(ctx, nil)
	return mux, nil
}

// releaseMux decrements the ref count and tears down the connection
// when the last holder leaves. Safe to call on a mux that's already
// failed — close() is idempotent.
func (c *LiveClient) releaseMux(m *wsMux) {
	c.muxMu.Lock()
	m.mu.Lock()
	m.refs--
	shouldClose := m.refs <= 0
	m.mu.Unlock()
	if shouldClose {
		m.close(nil)
		if c.mux == m {
			c.mux = nil
		}
	}
	c.muxMu.Unlock()
}

// waitReady blocks until connection_ack is received or the mux fails.
// Returns nil on ack, an error on dial-side failure or ctx.Done.
// Safe to call from multiple goroutines — readyCh is only closed once.
func (m *wsMux) waitReady(ctx context.Context) error {
	select {
	case <-m.readyCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-m.doneCh:
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.err != nil {
			return m.err
		}
		return errWSClosedBeforeAck
	case <-time.After(10 * time.Second):
		return errWSAckTimeout
	}
}

// subscribe registers a new subscription on the mux and sends the
// GraphQL "subscribe" frame. Returns the wsSub (caller reads from
// framesCh / errCh) and an unsubscribe func that MUST be called
// exactly once — typically via defer. The unsubscribe sends a
// "complete" frame and removes the sub from the dispatch table.
func (m *wsMux) subscribe(ctx context.Context, operationName, query string, variables map[string]any) (*wsSub, func(), error) {
	m.mu.Lock()
	if m.shutdown {
		err := m.err
		m.mu.Unlock()
		if err == nil {
			err = errWSMuxClosed
		}
		return nil, nil, err
	}
	sub := &wsSub{
		id:       uuid.NewString(),
		framesCh: make(chan json.RawMessage, 16),
		errCh:    make(chan error, 1),
	}
	m.subs[sub.id] = sub
	m.mu.Unlock()

	payload, _ := json.Marshal(map[string]any{
		"operationName": operationName,
		"query":         query,
		"variables":     variables,
	})
	frame := map[string]any{
		"id":      sub.id,
		"type":    "subscribe",
		"payload": json.RawMessage(payload),
	}
	if err := m.writeJSON(ctx, frame); err != nil {
		m.mu.Lock()
		delete(m.subs, sub.id)
		m.mu.Unlock()
		return nil, nil, fmt.Errorf("ws subscribe: %w", err)
	}

	unsubscribe := func() {
		m.mu.Lock()
		if _, ok := m.subs[sub.id]; !ok {
			m.mu.Unlock()
			return
		}
		delete(m.subs, sub.id)
		shutdown := m.shutdown
		m.mu.Unlock()
		if shutdown {
			return
		}
		// Best-effort "complete" frame — if the write fails the
		// server will clean up when the connection eventually drops.
		complete := map[string]any{"id": sub.id, "type": "complete"}
		writeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = m.writeJSON(writeCtx, complete)
		cancel()
	}
	return sub, unsubscribe, nil
}

// writeJSON serialises v and writes one text frame. Serialises across
// concurrent callers via writeMu — coder/websocket panics on
// concurrent writes.
func (m *wsMux) writeJSON(ctx context.Context, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	if m.conn == nil {
		return errWSNoConn
	}
	return m.conn.Write(ctx, websocket.MessageText, data)
}

// receive is the mux's single reader goroutine. It decodes every
// incoming frame and dispatches to the matching wsSub by id.
// Terminal errors (connection_error, read failures) close the mux
// and deliver the error to every active sub.
func (m *wsMux) receive() {
	defer close(m.doneCh)

	ackDelivered := false
	markReady := func() {
		if ackDelivered {
			return
		}
		ackDelivered = true
		close(m.readyCh)
	}

	for {
		// Per-frame read timeout is generous — Rivian's gateway ka's
		// aren't super regular and an idle VehicleState subscription
		// can go minutes between frames. If the server genuinely
		// stops responding, the outer TCP keepalive eventually kills
		// the conn and we'll break out here.
		readCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		_, data, err := m.conn.Read(readCtx)
		cancel()
		if err != nil {
			if m.onClose != nil {
				m.onClose(websocket.CloseStatus(err), err)
			}
			// Before ack, a read error ends up as the mux's terminal
			// err; waitReady picks it up via doneCh and surfaces a
			// descriptive message to the caller.
			m.close(fmt.Errorf("ws read: %w", err))
			return
		}
		var frame wsFrame
		if err := json.Unmarshal(data, &frame); err != nil {
			continue // skip malformed single frame
		}
		switch frame.Type {
		case "connection_ack":
			markReady()
		case "ping":
			// graphql-ws: a ping is answered with a pong, as Rivian's app does. Counted, to learn whether the gateway sends any.
			noteWSPing()
			pctx, pcancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = m.writeJSON(pctx, map[string]string{"type": "pong"})
			pcancel()
		case "ka", "pong":
			// keepalive; ignore.
		case "next":
			if sub := m.lookup(frame.ID); sub != nil {
				// Non-blocking send so one slow consumer can't stall
				// the whole receiver. If the channel is full we drop
				// the frame (the next one will arrive shortly), counted
				// and logged by deliverFrame.
				m.deliverFrame(sub, frame.Payload)
			}
		case "error":
			if sub := m.lookup(frame.ID); sub != nil {
				m.deliverSubErr(sub, fmt.Errorf("%w: %s", errWSServerError, string(frame.Payload)))
			}
		case "complete":
			if sub := m.lookup(frame.ID); sub != nil {
				m.deliverSubErr(sub, errWSCompleted)
			}
		case "connection_error":
			var termErr error
			if strings.Contains(string(frame.Payload), "Unauthenticated") {
				termErr = errWSUnauthenticated
			} else {
				termErr = &wsTextError{kind: "ws connection_error", text: string(frame.Payload)}
			}
			m.close(termErr)
			return
		default:
			// Unknown frame type — skip.
		}
	}
}

// errWSServerError marks a graphql-ws "error" frame: the server refused the
// subscription (as opposed to a "complete", which is routine churn).
var errWSServerError = errors.New("ws server error")

// Fixed-text WebSocket failures of our own: Describe renders them by their text.
var (
	errWSClosedBeforeAck = errors.New("ws mux closed before ack")
	errWSAckTimeout      = errors.New("ws await ack: timeout")
	errWSMuxClosed       = errors.New("ws mux: closed")
	errWSNoConn          = errors.New("ws mux: no connection")
	errWSCompleted       = errors.New("ws subscription completed by server")
)

// wsDialError is a failed WebSocket dial. Error() is the same text as before; it keeps the handshake status (when the server answered)
// so Describe can show it without the cause.
type wsDialError struct {
	status int
	cause  error
}

func (e *wsDialError) Error() string { return "ws dial: " + e.cause.Error() }
func (e *wsDialError) Unwrap() error { return e.cause }

// lookup returns the sub registered under id, or nil.
func (m *wsMux) lookup(id string) *wsSub {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.subs[id]
}

// deliverSubErr sends a terminal error to sub.errCh once, then
// removes it from the dispatch table.
func (m *wsMux) deliverSubErr(sub *wsSub, err error) {
	m.mu.Lock()
	delete(m.subs, sub.id)
	m.mu.Unlock()
	select {
	case sub.errCh <- err:
	default:
	}
}

// close tears down the mux. Delivers err to every active sub, closes
// the conn, and marks the mux as shutdown so further subscribe()
// calls fail fast. Idempotent.
// leaseWatchEvery is how often an open stream asks whether the site still holds the lease (a memory read).
const leaseWatchEvery = time.Second

// watchLease closes the mux, with ErrLeaseLost for its subscribers, within one tick of the site losing the lease. It ends with the mux.
func (m *wsMux) watchLease(held func() bool) {
	t := time.NewTicker(leaseWatchEvery)
	defer t.Stop()
	for {
		select {
		case <-m.doneCh:
			return
		case <-t.C:
			if !held() {
				m.close(ErrLeaseLost)
				return
			}
		}
	}
}

func (m *wsMux) close(err error) {
	m.mu.Lock()
	if m.shutdown {
		m.mu.Unlock()
		return
	}
	m.shutdown = true
	if err != nil && m.err == nil {
		m.err = err
	}
	subs := make([]*wsSub, 0, len(m.subs))
	for _, s := range m.subs {
		subs = append(subs, s)
	}
	m.subs = map[string]*wsSub{}
	m.mu.Unlock()

	termErr := err
	if termErr == nil {
		termErr = errWSMuxClosed
	}
	for _, s := range subs {
		select {
		case s.errCh <- termErr:
		default:
		}
	}
	if m.conn != nil {
		_ = m.conn.Close(websocket.StatusNormalClosure, "bye")
	}
}

// wsDialOptions are the options for the subscription WebSocket
// handshake. The connection is shared by every subscription
// (vehicleState, charging, parallax), so the one handshake carries the
// same X-Rivolt-Version the REST calls send (applyBaseHeaders): Rivian
// can attribute the traffic to a Rivolt build either way.
// wsURL is the subscription gateway to dial: the production endpoint unless a
// test points the client elsewhere.
func (c *LiveClient) wsURL() string {
	if c.wsEndpointOverride != "" {
		return c.wsEndpointOverride
	}
	return wsEndpoint
}

// Bounds on opening the shared socket. Variables so tests can shorten them.
var (
	wsDialTimeout      = newTunable(15 * time.Second)
	wsInitWriteTimeout = 10 * time.Second
)

func (c *LiveClient) wsDialOptions() *websocket.DialOptions {
	h := http.Header{}
	h.Set("X-Rivolt-Version", c.rivoltVersion)
	return &websocket.DialOptions{
		Subprotocols: []string{"graphql-transport-ws"},
		HTTPHeader:   h,
		HTTPClient:   c.wsHTTPClient,
	}
}

// reportWS tells the breaker how a WebSocket dial and ack went. These calls pass
// the breaker's gate like any other, but they do not go through the GraphQL call
// path that reports outcomes, so a half-open probe spent on one would never
// report. A cancelled context says nothing about Rivian and is not reported (the
// probe deadline covers it); anything else that failed is a transient failure,
// which reopens a half-open breaker without counting toward a trip.
func (c *LiveClient) reportWS(ctx context.Context, err error) {
	if c.breaker == nil {
		return
	}
	switch {
	case err == nil:
		c.breaker.ObserveSuccess()
	case errors.Is(err, context.Canceled) || ctx.Err() != nil:
	default:
		c.breaker.Observe(ClassTransient)
	}
}

// wsCloseClass is the result class a WebSocket close code counts under (rivolt_rivian_results_total{op="ws_close"}). The Rivian app's own
// handling (APK study, Nov 9): 4420 is the connection TTL (reopen at once, about every 3 minutes), 1013 "try again later" is the throttle on
// connect (the app does not reopen), 4401 is unauthenticated (the app logs out), 4410 is "do not reopen". -1: no close frame (a dropped
// connection or a read timeout).
func wsCloseClass(code websocket.StatusCode) string {
	switch code {
	case 4420, websocket.StatusNormalClosure:
		return "success"
	case websocket.StatusTryAgainLater:
		return "rate_limited"
	case 4401:
		return "user_action"
	case 4410:
		return "unknown"
	case -1, websocket.StatusGoingAway, websocket.StatusAbnormalClosure:
		return "transient"
	default:
		return "unknown"
	}
}

// noteWSClose counts how a subscription connection ended, and says so for the codes that are not the routine TTL: 1013, 4401 and 4410 mean
// Rivian refused or ended the session, which the tuning of the takeover pacing (G7) and the reconnect handling depend on seeing.
func (c *LiveClient) noteWSClose(code websocket.StatusCode, err error) {
	class := wsCloseClass(code)
	if c.results != nil {
		c.results.OnResult("ws_close", class)
	}
	switch code {
	case websocket.StatusTryAgainLater, 4401, 4410:
		slog.Warn("rivian ws closed by the server", "code", int(code), "class", class, "err", Describe(err))
	}
}
