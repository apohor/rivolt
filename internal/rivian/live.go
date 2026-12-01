package rivian

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	oteltrace "go.opentelemetry.io/otel/trace"
)

// DefaultEndpoint is the Rivian Owner App GraphQL gateway. Unofficial.
const DefaultEndpoint = "https://rivian.com/api/gql/gateway/graphql"

// DefaultClientName identifies us as the Android Owner App. The
// iOS client name triggers server-side @defer of gnssLocation on
// the WS subscription, which our single-shot frame parser drops.
const DefaultClientName = "com.rivian.android.consumer"

// DefaultClientVersion is paired with DefaultClientName; keep them
// in sync to avoid a never-shipped hybrid fingerprint.
const DefaultClientVersion = "3.6.0-3989"

// DefaultUserAgent matches the iOS app verbatim; the gateway 403s on modified UAs.
const DefaultUserAgent = "RivianApp/4400 CFNetwork/1498.700.2 Darwin/23.6.0"

// DefaultAccept stays application/json. The iOS multipart/mixed value
// makes the gateway @defer fields like gnssLocation into separate parts
// our single-shot json.Unmarshal can't reassemble.
const DefaultAccept = "application/json"

// applyBaseHeaders sets the headers every Rivian-gateway request needs.
// Auth (a-sess / u-sess / csrf-token) layered on top via extraHeaders.
// Accept-Encoding is intentionally unset so net/http handles gzip.
func (c *LiveClient) applyBaseHeaders(h http.Header) {
	h.Set("Content-Type", "application/json")
	h.Set("Accept", DefaultAccept)
	h.Set("Accept-Language", "en-US,en;q=0.9")
	h.Set("User-Agent", DefaultUserAgent)
	h.Set("apollographql-client-name", c.clientName)
	h.Set("apollographql-client-version", c.clientVersion)
	h.Set("X-Rivolt-Version", c.rivoltVersion)
}

// WithoutRefresh makes the client refuse every a-sess/csrf re-mint after the first (ErrRefreshRefused). Only the cloud probe uses it.
func (c *LiveClient) WithoutRefresh() *LiveClient {
	c.refuseRefresh = true
	return c
}

// WithCloseCodeObserver receives the raw close code of every subscription WebSocket (nil removes it).
func (c *LiveClient) WithCloseCodeObserver(f func(code int)) *LiveClient {
	c.closeCode = f
	return c
}

// ErrRefreshRefused is returned instead of minting a new a-sess/csrf pair when the client was built WithoutRefresh.
var ErrRefreshRefused = errors.New("rivian: session refresh refused by this client")

// ErrMFARequired signals an OTP challenge; resubmit Login on the same
// client with Credentials.OTP populated.
var ErrMFARequired = errors.New("rivian: MFA code required")

// LiveClient talks to the real Rivian Owner App GraphQL gateway.
// All exported methods are safe to call concurrently.
type LiveClient struct {
	// actions notes every request made to Rivian, per vehicle, for
	// wake attribution (actions.go).
	actions actionLog

	httpClient *http.Client
	endpoint   string
	// chargingEndpoint overrides DefaultChargingEndpoint for the receipts
	// calls (tests point it at a stub gateway).
	chargingEndpoint string
	// wsEndpointOverride points the WebSocket dial somewhere else (tests).
	wsEndpointOverride string
	// wsHTTPClient dials the WebSocket when set (nil: the library default).
	wsHTTPClient  *http.Client
	clientName    string
	clientVersion string
	// rivoltVersion is stamped into X-Rivolt-Version. Defaults to "dev".
	rivoltVersion string

	// upstreamGate, when non-nil, short-circuits outbound calls with its error.
	upstreamGate func(ctx context.Context) error
	// streamHeld, when set (RIVOLT_LEASE_GUARD enforce), says whether this site still holds the HA lease. A WebSocket that is already up is
	// closed within a second of it turning false; new dials are refused by upstreamGate.
	streamHeld func() bool

	// breaker, when non-nil, observes every classified outcome and
	// can short-circuit calls before they hit the network. Distinct
	// from upstreamGate so the kill switch (operator-driven) and
	// the breaker (failure-driven) compose without one needing to
	// know about the other.
	breaker *Breaker
	// results, when set, counts every call's outcome (WithResultObserver).
	results ResultObserver
	// refuseRefresh makes every a-sess/csrf re-mint fail with ErrRefreshRefused (WithoutRefresh); the cloud probe sets it, production never.
	refuseRefresh bool
	// closeCode, when set, receives the raw WebSocket close code of every subscription connection (WithCloseCodeObserver).
	closeCode func(code int)

	// rateLimit, when non-nil, gates outbound calls on a global
	// token bucket. Set via WithRateLimit. Built around an
	// interface to keep this package free of internal/ratelimit
	// imports — main.go does the wiring.
	rateLimit RateLimiter

	// reauthSink fires on classified UserAction errors so callers can
	// persist users.needs_reauth. Best-effort; failures are not surfaced.
	reauthSink func(ctx context.Context, reason string)
	// reauthGuard, when set, can veto a needs_reauth raise (see WithReauthGuard).
	reauthGuard func(ctx context.Context, usedSess string) bool
	// sessionVersion is the stored session's updated_at (unix nanos) this client last
	// knew it by, 0 when unknown. See SessionVersion.
	sessionVersion atomic.Pointer[versionedSession]

	mu               sync.Mutex
	csrfToken        string
	appSessionToken  string // "a-sess" header
	userSessionToken string // "u-sess" header
	email            string // owner's email, populated on successful Login
	pendingOTPToken  string // populated when the server returns an MFA challenge
	pendingOTPEmail  string
	authenticatedAt  time.Time

	// authReady is closed when the client holds a non-empty
	// userSessionToken. Replaced with a fresh open channel by
	// Logout so a future re-login produces a new ready signal.
	// Mutated only under c.mu via signalAuthReadyLocked /
	// resetAuthReadyLocked.
	authReady chan struct{}

	// reauthState is an atomic mirror of needs_reauth read on every outbound
	// call; lock-free so doGraphQL can flip it without deadlocking c.mu.
	reauthState atomic.Pointer[reauthSnapshot]

	// Ring buffer of recent ChargingSession WS frames for debugging.
	framesMu     sync.Mutex
	recentFrames []ChargingFrame
	maxFrames    int

	// Shared WS multiplexer; lazily dialled, torn down on last release.
	muxMu sync.Mutex
	mux   *wsMux
}

// ChargingFrame is one raw ChargingSession push or lifecycle event.
// Event is set for lifecycle markers ("open", "error", "close");
// Raw carries the JSON payload for push frames.
type ChargingFrame struct {
	At        time.Time `json:"at"`
	VehicleID string    `json:"vehicle_id"`
	Event     string    `json:"event,omitempty"`
	Raw       string    `json:"raw,omitempty"`
	Err       string    `json:"err,omitempty"`
}

// RecordChargingFrame appends a raw frame to the ring buffer.
func (c *LiveClient) RecordChargingFrame(vehicleID string, raw []byte) {
	c.appendFrame(ChargingFrame{
		At:        time.Now().UTC(),
		VehicleID: vehicleID,
		Raw:       string(raw),
	})
}

// RecordChargingEvent appends a lifecycle marker to the ring buffer.
func (c *LiveClient) RecordChargingEvent(vehicleID, event, errMsg string) {
	c.appendFrame(ChargingFrame{
		At:        time.Now().UTC(),
		VehicleID: vehicleID,
		Event:     event,
		Err:       errMsg,
	})
}

func (c *LiveClient) appendFrame(f ChargingFrame) {
	c.framesMu.Lock()
	defer c.framesMu.Unlock()
	if c.maxFrames == 0 {
		c.maxFrames = 40
	}
	c.recentFrames = append(c.recentFrames, f)
	if len(c.recentFrames) > c.maxFrames {
		c.recentFrames = c.recentFrames[len(c.recentFrames)-c.maxFrames:]
	}
}

// RecentChargingFrames returns a copy of the ring buffer, most recent
// last. Filter by vehicleID if non-empty.
func (c *LiveClient) RecentChargingFrames(vehicleID string) []ChargingFrame {
	c.framesMu.Lock()
	defer c.framesMu.Unlock()
	out := make([]ChargingFrame, 0, len(c.recentFrames))
	for _, f := range c.recentFrames {
		if vehicleID != "" && f.VehicleID != vehicleID {
			continue
		}
		out = append(out, f)
	}
	return out
}

// NewLive returns a LiveClient with sane defaults.
func NewLive() *LiveClient {
	return &LiveClient{
		// otelhttp.NewTransport produces no spans when tracing is
		// disabled (no-op TracerProvider) and a CHILD span of the
		// inbound request when it's enabled — so the trace
		// rivolt → Rivian gateway is one continuous tree in Tempo.
		httpClient: &http.Client{
			Timeout:   30 * time.Second,
			Transport: otelhttp.NewTransport(http.DefaultTransport),
		},
		endpoint:      DefaultEndpoint,
		clientName:    DefaultClientName,
		clientVersion: DefaultClientVersion,
		rivoltVersion: "dev",
		authReady:     make(chan struct{}),
	}
}

// AuthReady returns a channel closed once the client has a usable
// session. See Account.AuthReady. Replaced on Logout.
func (c *LiveClient) AuthReady() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.authReady
}

// signalAuthReadyLocked closes the current authReady channel if it
// is still open. Caller must hold c.mu.
func (c *LiveClient) signalAuthReadyLocked() {
	if c.authReady == nil {
		c.authReady = make(chan struct{})
	}
	select {
	case <-c.authReady:
		// already closed; nothing to do
	default:
		close(c.authReady)
	}
}

// resetAuthReadyLocked replaces authReady with a fresh open channel
// so a Logout invalidates the previous ready signal. Caller must
// hold c.mu.
func (c *LiveClient) resetAuthReadyLocked() {
	c.authReady = make(chan struct{})
}

// WithRivoltVersion stamps the build version into X-Rivolt-Version.
func (c *LiveClient) WithRivoltVersion(v string) *LiveClient {
	v = strings.TrimSpace(v)
	if v == "" {
		v = "dev"
	}
	c.rivoltVersion = v
	return c
}

// ErrUpstreamPaused is returned when the operator kill switch is on.
var ErrUpstreamPaused = errors.New("rivian: upstream paused by operator")

// ErrNeedsReauth is returned when the per-user needs_reauth flag is set.
// Cleared on a successful Login.
var ErrNeedsReauth = errors.New("rivian: re-authentication required")

// WithUpstreamGate installs a pre-flight hook that short-circuits outbound
// calls when it returns non-nil. Pass nil to remove.
func (c *LiveClient) WithUpstreamGate(gate func(ctx context.Context) error) *LiveClient {
	c.upstreamGate = gate
	return c
}

// ErrLeaseLost is the error the subscribers of a WebSocket see when the site lost the HA lease and the stream was closed. It is not a Rivian
// failure: it must not count against the breaker or the account.
var ErrLeaseLost = errors.New("rivian: stream closed, this site no longer holds the lease")

// WithStreamLease installs the "does this site hold the lease" read used to cut open streams (nil removes it). Reads memory only.
func (c *LiveClient) WithStreamLease(held func() bool) *LiveClient {
	c.streamHeld = held
	return c
}

// ResultObserver receives the outcome of every call that reached Rivian's
// GraphQL gateway: op is the operation name (a fixed set), class is
// "success" or the ErrorClass label (transient, outage, rate_limited,
// user_action, unknown). main.go maps it onto rivolt_rivian_results_total,
// which the auth-failure alert keys on. Calls stopped before the network
// (kill switch, breaker open, rate limit) and our own cancellations are
// not reported.
type ResultObserver interface {
	OnResult(op, class string)
}

// DurationObserver is an optional second interface of a ResultObserver: it also receives how long each call that reached Rivian took, from the
// moment the request was sent to the end of the call (rivolt_rivian_request_seconds{op}). A call stopped before the network is not reported.
type DurationObserver interface {
	OnDuration(op string, d time.Duration)
}

// WithResultObserver attaches o (nil to remove).
func (c *LiveClient) WithResultObserver(o ResultObserver) *LiveClient {
	c.results = o
	return c
}

// WithBreaker attaches a circuit breaker. Every classified outcome
// from doGraphQLAt is reported to b; when b is open, checkUpstream
// returns ErrUpstreamBreakerOpen before we hit the network.
func (c *LiveClient) WithBreaker(b *Breaker) *LiveClient {
	c.breaker = b
	return c
}

// RateLimiter is the slice of ratelimit.Limiter the rivian package
// uses. Lives here as an interface to keep this package import-free
// of the limiter implementation (which depends on go-redis); main.go
// does the wiring.
//
// Allow returns (true, 0) on grant and (false, retryAfter) when out
// of budget. retryAfter feeds ErrRateLimited so callers can build a
// Retry-After response.
type RateLimiter interface {
	Allow(ctx context.Context, class string) (bool, time.Duration)
}

// ErrRateLimited is returned by checkUpstream when the global
// upstream token bucket is empty. Carries the retry-after so the
// api layer can map it to a 503 Retry-After.
type ErrRateLimited struct{ RetryAfter time.Duration }

func (e *ErrRateLimited) Error() string {
	return "rivian: rate limit exceeded; retry after " + e.RetryAfter.String()
}

// WithRateLimit attaches a global token-bucket gate. Calls
// without an explicit class go through the "main" class; the
// account-aware paths (Login, LoginWithOTP, getUserInformation)
// can be promoted by the caller via doGraphQLPriority.
func (c *LiveClient) WithRateLimit(rl RateLimiter) *LiveClient {
	c.rateLimit = rl
	return c
}

// WithReauthSink installs a callback fired on ClassUserAction errors.
func (c *LiveClient) WithReauthSink(sink func(ctx context.Context, reason string)) *LiveClient {
	c.reauthSink = sink
	return c
}

// reauthSnapshot is the immutable value behind LiveClient.reauthState.
type reauthSnapshot struct {
	needs  bool
	reason string
}

// NeedsReauth reports the in-memory needs_reauth flag and reason.
func (c *LiveClient) NeedsReauth() (bool, string) {
	s := c.reauthState.Load()
	if s == nil {
		return false, ""
	}
	return s.needs, s.reason
}

// SetNeedsReauth sets the flag without firing the sink. Used to hydrate
// from storage at startup; runtime classification goes through doGraphQLAt.
func (c *LiveClient) SetNeedsReauth(needs bool, reason string) {
	if !needs {
		c.reauthState.Store(&reauthSnapshot{})
		return
	}
	c.reauthState.Store(&reauthSnapshot{needs: true, reason: reason})
}

// checkUpstream runs the configured gate; nil gate allows.
func (c *LiveClient) checkUpstream(ctx context.Context) error {
	// Per-user re-auth takes precedence over the global gate —
	// except for explicit re-auth attempts (Login), which carry a
	// withBypassReauth ctx value so the user can sign in again
	// even when their stored session is flagged.
	if s := c.reauthState.Load(); s != nil && s.needs && !bypassReauth(ctx) {
		return ErrNeedsReauth
	}
	// Operator kill switch beats failure-driven backpressure: if the
	// human told us to stop, stop. The breaker only adds an extra
	// gate on top.
	if c.upstreamGate != nil {
		if err := c.upstreamGate(ctx); err != nil {
			return err
		}
	}
	// The rate limiter comes before the breaker: a half-open breaker admits one
	// probe, and a probe that the limiter then refuses never reaches Rivian, so it
	// would never report and the breaker would wait on it. The cost is a token
	// spent on a call the open breaker then refuses.
	if c.rateLimit != nil {
		// Class is propagated via context; default is "main". The
		// helper looks for the priority sentinel set by callers
		// that handle user-blocking calls (Login, LoginWithOTP).
		class := "main"
		switch {
		case priorityFromContext(ctx):
			class = "priority"
		case backgroundFromContext(ctx):
			class = "background"
		}
		ok, retry := c.rateLimit.Allow(ctx, class)
		if !ok {
			return &ErrRateLimited{RetryAfter: retry}
		}
	}
	if c.breaker != nil {
		if err := c.breaker.Allow(ctx); err != nil {
			return err
		}
	}
	return nil
}

// priorityCtxKey marks a context as "this call is user-blocking,
// give it the priority bucket". Set with WithPriority; read by
// checkUpstream.
type priorityCtxKey struct{}

// WithPriority returns a derived context that, when reached by
// checkUpstream, draws from the priority token bucket instead of
// the main one. Use for Login, LoginWithOTP, and any other call
// the UI is blocked on.
func WithPriority(ctx context.Context) context.Context {
	return context.WithValue(ctx, priorityCtxKey{}, true)
}

// backgroundCtxKey marks a context as timer-driven work no one waits on (schedule, OTA and receipts
// reads): it draws from the main bucket but may not spend its last tokens (ratelimit.ClassBackground).
type backgroundCtxKey struct{}

// WithBackground returns a derived context for background Rivian reads. Priority beats it.
func WithBackground(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundCtxKey{}, true)
}

// IsBackground reports whether ctx carries the background class (tests in the syncer packages check it).
func IsBackground(ctx context.Context) bool { return backgroundFromContext(ctx) }

func backgroundFromContext(ctx context.Context) bool {
	v, _ := ctx.Value(backgroundCtxKey{}).(bool)
	return v
}

func priorityFromContext(ctx context.Context) bool {
	v, _ := ctx.Value(priorityCtxKey{}).(bool)
	return v
}

// usedSessKey carries the u-sess a call was made with, so a rejection can be judged
// against the stored session (see WithReauthGuard) without taking the client lock.
type usedSessKey struct{}

func withUsedSession(ctx context.Context, uSess string) context.Context {
	if uSess == "" {
		return ctx
	}
	return context.WithValue(ctx, usedSessKey{}, uSess)
}

// SetSessionVersion records the stored session version (user_secrets updated_at) this
// client's session corresponds to; the zero time means unknown.
//
// The version belongs to the session (the user token) the client holds when this is called, and is remembered together with that token: a
// rejection is attributed to the version only if the call that was rejected used that same token (see SessionVersionFor). Call it right
// after the Restore or the sign-in that put the session in the client.
func (c *LiveClient) SetSessionVersion(v time.Time) {
	if v.IsZero() {
		c.sessionVersion.Store(nil)
		return
	}
	c.sessionVersion.Store(&versionedSession{ns: v.UnixNano(), token: c.Snapshot().UserSessionToken})
}

// versionedSession is the stored version and the user token it was learnt for, set and read as one.
type versionedSession struct {
	ns    int64
	token string
}

// SessionVersion is what SetSessionVersion last set (zero when unknown).
func (c *LiveClient) SessionVersion() time.Time {
	r := c.sessionVersion.Load()
	if r == nil || r.ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, r.ns).UTC()
}

// SessionVersionFor is the stored version for a call that was made with this user token: the version if the client learnt it for that very
// token, zero (unknown) otherwise. A call still in flight with a replaced session, answered after this client followed a sign-in made elsewhere
// and relearnt the new version, must not carry the new version: its rejection says nothing about the new session. Zero makes the raise defer.
func (c *LiveClient) SessionVersionFor(usedToken string) time.Time {
	r := c.sessionVersion.Load()
	if r == nil || r.ns == 0 || r.token != usedToken {
		return time.Time{}
	}
	return time.Unix(0, r.ns).UTC()
}

type sessionVersionKey struct{}

// WithSessionVersion is ctx marked with the session version a reauth sink call was made under (what LiveClient does before it calls the sink).
func WithSessionVersion(ctx context.Context, ver time.Time) context.Context {
	return context.WithValue(ctx, sessionVersionKey{}, ver)
}

// SessionVersionFrom is the session version a reauth sink call was made under (see
// db.RaiseNeedsReauthIfCurrent); zero when unknown.
func SessionVersionFrom(ctx context.Context) time.Time {
	v, _ := ctx.Value(sessionVersionKey{}).(time.Time)
	return v
}

// WithReauthGuard installs a check run before a rejected call raises needs_reauth.
// superseded gets the u-sess the failed call used and reports whether the stored session
// is a different, newer one (the user signed in again on another pod and this client has
// not caught up). Then the rejection says nothing about the user's real session, so the
// flag stays down. It runs on the failure path while the client lock may be held: it
// must not call back into the client.
func (c *LiveClient) WithReauthGuard(superseded func(ctx context.Context, usedSess string) bool) *LiveClient {
	c.reauthGuard = superseded
	return c
}

// markNeedsReauth publishes the flag and fires the sink on the rising edge.
func (c *LiveClient) markNeedsReauth(ctx context.Context, reason string) {
	if used, _ := ctx.Value(usedSessKey{}).(string); used != "" && c.reauthGuard != nil && c.reauthGuard(ctx, used) {
		return
	}
	next := &reauthSnapshot{needs: true, reason: reason}
	prev := c.reauthState.Swap(next)
	if prev != nil && prev.needs {
		return
	}
	if c.reauthSink != nil {
		// The version of the session the rejected call used, not whatever the client holds by now (see SessionVersionFor). A call with no
		// session token (a login) has none to attribute: the current version, as before.
		ver := c.SessionVersion()
		if used, _ := ctx.Value(usedSessKey{}).(string); used != "" {
			ver = c.SessionVersionFor(used)
		}
		c.reauthSink(WithSessionVersion(ctx, ver), reason)
	}
}

// clearNeedsReauth resets the flag on a successful Login. The sink runs even when this
// pod's copy of the flag was already false: another pod may have raised it since this
// one last looked, and the stored flag must clear with the sign-in.
func (c *LiveClient) clearNeedsReauth(ctx context.Context) {
	c.reauthState.Store(&reauthSnapshot{})
	if c.reauthSink != nil {
		// Empty reason signals "clear the flag" to the sink.
		c.reauthSink(ctx, "")
	}
}

// WithEndpoint points the client at an alternate GraphQL URL.
func (c *LiveClient) WithEndpoint(url string) *LiveClient {
	c.endpoint = url
	return c
}

// WithChargingEndpoint points the charging gateway (session history, receipts) at another URL.
// Only the forward e2e test binary calls it (cmd/rivolt/rivian_endpoint_e2e.go).
func (c *LiveClient) WithChargingEndpoint(url string) *LiveClient {
	c.chargingEndpoint = url
	return c
}

// WithWSEndpoint points the subscription WebSocket at another URL and dials it with h, so a
// caller that restricts where the REST client may connect restricts the socket the same way.
// Only the forward e2e test binary calls it.
func (c *LiveClient) WithWSEndpoint(url string, h *http.Client) *LiveClient {
	c.wsEndpointOverride = url
	c.wsHTTPClient = h
	return c
}

// WithHTTPClient installs a custom *http.Client.
func (c *LiveClient) WithHTTPClient(h *http.Client) *LiveClient {
	c.httpClient = h
	return c
}

// graphQLRequest is the request body the gateway expects.
type graphQLRequest struct {
	OperationName string `json:"operationName"`
	Query         string `json:"query"`
	Variables     any    `json:"variables"`
}

// graphQLError is one entry from a failed GraphQL response.
type graphQLError struct {
	Message    string   `json:"message"`
	Path       []string `json:"path,omitempty"`
	Extensions struct {
		Code string `json:"code,omitempty"`
	} `json:"extensions"`
}

// graphQLResponse is the outer envelope.
type graphQLResponse[T any] struct {
	Data   T              `json:"data"`
	Errors []graphQLError `json:"errors,omitempty"`
}

// doGraphQL posts to c.endpoint; extraHeaders layer on top of the base set.
//
// Authenticated data-plane calls (those carrying a non-empty u-sess)
// get one automatic heal attempt: if Rivian rejects the call with an
// auth-flavored UserAction error, a stale a-sess/csrf is a common and
// cheap-to-fix cause, so we force a fresh CreateCSRFToken and retry
// once before letting needs_reauth trip. The userSessionToken itself
// has no refresh path (verified against the Owner App), so a genuinely
// dead u-sess fails the retry too and flips the flag exactly as before.
func doGraphQL[T any](ctx context.Context, c *LiveClient, req graphQLRequest, extraHeaders map[string]string) (T, error) {
	ctx = withUsedSession(ctx, extraHeaders["u-sess"])
	// Heal authenticated data-plane calls (those carrying u-sess). Note
	// this is deliberately NOT gated on bypassReauth: the admin
	// RefreshSession probe sets bypassReauth to get past the
	// needs_reauth gate, but it still wants the csrf-refresh retry.
	// Login — the only other bypassReauth user — passes nil headers, so
	// it has no u-sess and never reaches this path.
	healable := extraHeaders["u-sess"] != "" &&
		req.OperationName != "CreateCSRFToken" &&
		!retriedCSRF(ctx)
	if !healable {
		return doGraphQLAt[T](ctx, c, c.endpoint, req, extraHeaders)
	}

	// First attempt: defer the needs_reauth mark so a heal can pre-empt it.
	out, err := doGraphQLAt[T](withDeferReauth(ctx), c, c.endpoint, req, extraHeaders)
	if err == nil {
		return out, nil
	}
	var ue *UpstreamError
	if !errors.As(err, &ue) || ue.Class != ClassUserAction || !marksReauth(req.OperationName, ue.Reason) {
		// Not an auth-heal candidate. The deferred mark was withheld,
		// but non-auth errors never mark anyway, so nothing to undo.
		return out, err
	}
	// Auth-flavored failure: refresh a-sess/csrf and retry once. Every
	// doGraphQL call runs with c.mu already held by the data-plane
	// method (Vehicles, VehicleState, ...), so the refresh is lock-free.
	if rerr := c.forceRefreshCSRFLocked(ctx); rerr != nil {
		// Couldn't refresh — treat as a genuine auth failure and mark.
		c.markNeedsReauth(ctx, ue.Reason)
		return out, err
	}
	// retriedCSRF makes the inner call skip the heal path and mark on
	// its own if it still fails.
	return doGraphQLAt[T](withRetriedCSRF(ctx), c, c.endpoint, req, c.authHeaders())
}

// sessionHeaders reads the session headers under the client lock, for a call made
// without holding it (doGraphQLDetached); ErrNotAuthenticated when signed out.
func (c *LiveClient) sessionHeaders() (map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.userSessionToken == "" {
		return nil, ErrNotAuthenticated
	}
	return c.authHeaders(), nil
}

// doGraphQLDetached is doGraphQL for a data-plane call made WITHOUT holding
// c.mu: the caller takes the tokens (authHeaders) under the lock, releases it,
// and calls this, so a slow upstream call (a 30-second trip plan) no longer
// blocks that user's WebSocket reconnects, REST seeds, Authenticated() checks
// and API handlers behind the lock. The csrf heal, which rewrites the shared
// tokens, takes the lock only for the refresh.
func doGraphQLDetached[T any](ctx context.Context, c *LiveClient, req graphQLRequest, headers map[string]string) (T, error) {
	ctx = withUsedSession(ctx, headers["u-sess"])
	if headers["u-sess"] == "" || retriedCSRF(ctx) {
		return doGraphQLAt[T](ctx, c, c.endpoint, req, headers)
	}
	out, err := doGraphQLAt[T](withDeferReauth(ctx), c, c.endpoint, req, headers)
	if err == nil {
		return out, nil
	}
	var ue *UpstreamError
	if !errors.As(err, &ue) || ue.Class != ClassUserAction || !marksReauth(req.OperationName, ue.Reason) {
		return out, err
	}
	c.mu.Lock()
	var rerr error
	// If another call already minted a new a-sess/csrf pair while this one was
	// in flight, this call failed on the pair it was sent with, not the current
	// one: retry with the current pair. Minting again would invalidate the pair
	// the other call just got and set off a CreateCSRFToken ping-pong.
	if c.appSessionToken == headers["a-sess"] && c.csrfToken == headers["csrf-token"] {
		rerr = c.forceRefreshCSRFLocked(ctx)
	}
	fresh := c.authHeaders()
	c.mu.Unlock()
	if rerr != nil {
		c.markNeedsReauth(ctx, ue.Reason)
		return out, err
	}
	// The pair is empty while another call's refresh is mid-flight, or after it
	// failed (forceRefreshCSRFLocked clears it first). Retrying then would send a
	// request with no a-sess/csrf at all; the other call is the one that marks.
	if fresh["a-sess"] == "" || fresh["csrf-token"] == "" {
		return out, err
	}
	return doGraphQLAt[T](withRetriedCSRF(ctx), c, c.endpoint, req, fresh)
}

// forceRefreshCSRFLocked discards the current a-sess/csrf pair and mints
// a fresh one via CreateCSRFToken. The userSessionToken is untouched.
// Caller must hold c.mu (the doGraphQL heal path and RefreshSession
// both already do). CreateCSRFToken runs under bypassReauth so a
// failure here doesn't itself flip the flag we're trying to clear.
func (c *LiveClient) forceRefreshCSRFLocked(ctx context.Context) error {
	if c.refuseRefresh {
		return ErrRefreshRefused
	}
	c.csrfToken = ""
	c.appSessionToken = ""
	return c.ensureCSRF(withBypassReauth(ctx))
}

// ctxBypassBreaker, when set on the request context, instructs
// doGraphQLAt to skip both the breaker gate (Allow) and the outcome
// Observe. Used by admin-only debug paths (RawGraphQL, PlanTripRaw,
// IntrospectInputType) so a fan-out of failed diagnostic calls can't
// trip the production hot-path's circuit breaker. The shared breaker
// is for protecting Rivian from real-traffic storms; operator-driven
// diagnostics are not real traffic.
type ctxKeyBypassBreaker struct{}

// withBypassBreaker returns a child context tagged so doGraphQLAt
// skips breaker side-effects on the call running under it.
func withBypassBreaker(ctx context.Context) context.Context {
	return context.WithValue(ctx, ctxKeyBypassBreaker{}, true)
}

func bypassBreaker(ctx context.Context) bool {
	v, _ := ctx.Value(ctxKeyBypassBreaker{}).(bool)
	return v
}

// ctxKeyBypassReauth marks a context as "this call is a deliberate
// re-authentication attempt, skip the per-user needs_reauth gate".
// Login is the only legitimate user of it: needs_reauth is supposed
// to halt *background* traffic on a stale session, but the user
// voluntarily submitting fresh credentials is the way out of that
// state. Without this bypass, a flagged user can never sign in
// again because every login attempt is short-circuited by its own
// stale flag (CreateCSRFToken errors with ErrNeedsReauth).
type ctxKeyBypassReauth struct{}

func withBypassReauth(ctx context.Context) context.Context {
	return context.WithValue(ctx, ctxKeyBypassReauth{}, true)
}

func bypassReauth(ctx context.Context) bool {
	v, _ := ctx.Value(ctxKeyBypassReauth{}).(bool)
	return v
}

// ctxKeyDeferReauth marks a call whose auth-flavored failure should NOT
// immediately flip needs_reauth — the doGraphQL retry wrapper sets it
// on the first attempt so a CSRF refresh can pre-empt the flag. The
// error is still classified and returned; only the side-effect mark is
// withheld. The retry (run without this flag) marks if it also fails.
type ctxKeyDeferReauth struct{}

func withDeferReauth(ctx context.Context) context.Context {
	return context.WithValue(ctx, ctxKeyDeferReauth{}, true)
}

func deferReauth(ctx context.Context) bool {
	v, _ := ctx.Value(ctxKeyDeferReauth{}).(bool)
	return v
}

// ctxKeyRetriedCSRF marks the second (post-refresh) attempt so the
// retry wrapper doesn't loop: a heal is tried at most once per call.
type ctxKeyRetriedCSRF struct{}

func withRetriedCSRF(ctx context.Context) context.Context {
	return context.WithValue(ctx, ctxKeyRetriedCSRF{}, true)
}

func retriedCSRF(ctx context.Context) bool {
	v, _ := ctx.Value(ctxKeyRetriedCSRF{}).(bool)
	return v
}

// resultClass is the ResultObserver label for a finished call; ok=false
// for an outcome that isn't Rivian's (our own context cancelled).
func resultClass(ctx context.Context, err error) (string, bool) {
	if err == nil {
		return "success", true
	}
	// First: a cancelled call surfaces as a transient UpstreamError too,
	// and it says nothing about Rivian.
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return "", false
	}
	var ue *UpstreamError
	if errors.As(err, &ue) {
		return ue.Class.String(), true
	}
	return ClassUnknown.String(), true
}

// doGraphQLAt is doGraphQL targeted at an arbitrary URL (e.g. the charging endpoint).
func doGraphQLAt[T any](ctx context.Context, c *LiveClient, url string, req graphQLRequest, extraHeaders map[string]string) (result T, err error) {
	var zero T
	if err := checkPermit(ctx, req.OperationName); err != nil {
		return zero, err
	}
	ctx = withUsedSession(ctx, extraHeaders["u-sess"])
	skipBreaker := bypassBreaker(ctx)
	if !skipBreaker {
		if err := c.checkUpstream(ctx); err != nil {
			return zero, err
		}
	}
	var sentAt time.Time // set when the request is about to leave: the start of rivolt_rivian_request_seconds
	c.noteAction(vehicleOf(req.Variables), "request", req.OperationName, actionReason(ctx))

	// Wrap the call in a span named after the GraphQL operation so
	// Tempo shows "rivian.<Op>" in the trace tree instead of just
	// "HTTP POST". The otelhttp.Transport on c.httpClient still
	// produces a child HTTP span underneath this one — useful when
	// we eventually want to see TLS / connect timing separately.
	ctx, span := otel.Tracer("rivolt/rivian").Start(ctx, "rivian."+req.OperationName,
		oteltrace.WithSpanKind(oteltrace.SpanKindClient),
		oteltrace.WithAttributes(
			attribute.String("graphql.operation.name", req.OperationName),
			attribute.String("graphql.endpoint", url),
		),
	)
	defer func() {
		// Mark the span as errored when the call returns an
		// *UpstreamError so Tempo highlights the failed branch and
		// stamps the error class as a queryable attribute.
		if c.results != nil {
			if class, ok := resultClass(ctx, err); ok {
				c.results.OnResult(req.OperationName, class)
				if do, isDO := c.results.(DurationObserver); isDO && !sentAt.IsZero() {
					do.OnDuration(req.OperationName, time.Since(sentAt))
				}
			}
		}
		if err != nil {
			var ue *UpstreamError
			if errors.As(err, &ue) {
				span.SetAttributes(
					attribute.String("rivian.error.class", ue.Class.String()),
					attribute.Int("rivian.http.status", ue.HTTPStatus),
				)
				if c.breaker != nil && !skipBreaker {
					c.breaker.Observe(ue.Class)
				}
			}
			span.RecordError(err)
		} else if c.breaker != nil && !skipBreaker {
			// Successful 2xx with no GraphQL errors: closes the
			// breaker if it was half-open.
			c.breaker.ObserveSuccess()
		}
		span.End()
	}()

	body, err := json.Marshal(req)
	if err != nil {
		return zero, fmt.Errorf("marshal %s: %w", req.OperationName, err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return zero, fmt.Errorf("build request: %w", err)
	}
	c.applyBaseHeaders(httpReq.Header)
	for k, v := range extraHeaders {
		if v != "" {
			httpReq.Header.Set(k, v)
		}
	}

	sentAt = time.Now()
	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		class, reason := ClassifyNetwork(err)
		ue := &UpstreamError{Class: class, Op: req.OperationName, Reason: reason, Cause: err}
		if class == ClassUserAction && marksReauth(req.OperationName, reason) && !bypassReauth(ctx) && !deferReauth(ctx) {
			c.markNeedsReauth(ctx, reason)
		}
		return zero, ue
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return zero, &UpstreamError{
			Class:      ClassTransient,
			Op:         req.OperationName,
			HTTPStatus: resp.StatusCode,
			Reason:     "read body",
			Cause:      err,
		}
	}
	if resp.StatusCode >= 400 {
		class, reason := ClassifyHTTP(resp.StatusCode, string(raw))
		ue := &UpstreamError{
			Class:      class,
			Op:         req.OperationName,
			HTTPStatus: resp.StatusCode,
			Reason:     reason,
			Cause:      fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncate(string(raw), 256)),
		}
		if class == ClassUserAction && marksReauth(req.OperationName, reason) && !bypassReauth(ctx) && !deferReauth(ctx) {
			c.markNeedsReauth(ctx, reason)
		}
		return zero, ue
	}

	var out graphQLResponse[T]
	if err := json.Unmarshal(raw, &out); err != nil {
		return zero, &UpstreamError{
			Class:  ClassTransient,
			Op:     req.OperationName,
			Reason: "decode",
			Cause:  fmt.Errorf("%w: %s", err, truncate(string(raw), 256)),
		}
	}
	if len(out.Errors) > 0 {
		first := out.Errors[0]
		class, reason := ClassifyGraphQL(first.Extensions.Code, first.Message)
		msgs := make([]string, 0, len(out.Errors))
		for _, e := range out.Errors {
			msgs = append(msgs, e.Message)
		}
		ue := &UpstreamError{
			Class:   class,
			Op:      req.OperationName,
			ExtCode: first.Extensions.Code,
			Reason:  reason,
			Cause:   fmt.Errorf("%s", strings.Join(msgs, "; ")),
		}
		if class == ClassUserAction && marksReauth(req.OperationName, reason) && !bypassReauth(ctx) && !deferReauth(ctx) {
			c.markNeedsReauth(ctx, reason)
		}
		return zero, ue
	}
	return out.Data, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ----- Auth queries ---------------------------------------------------

const (
	qCreateCSRF = `mutation CreateCSRFToken { createCsrfToken { __typename csrfToken appSessionToken } }`

	qLogin = `mutation Login($email: String!, $password: String!) {
  login(email: $email, password: $password) {
    __typename
    ... on MobileLoginResponse { userSessionToken }
    ... on MobileMFALoginResponse { otpToken }
  }
}`

	qLoginOTP = `mutation LoginWithOTP($email: String!, $otpCode: String!, $otpToken: String!) {
  loginWithOTP(email: $email, otpCode: $otpCode, otpToken: $otpToken) {
    __typename userSessionToken
  }
}`
)

type createCSRFData struct {
	CreateCsrfToken struct {
		CSRFToken       string `json:"csrfToken"`
		AppSessionToken string `json:"appSessionToken"`
	} `json:"createCsrfToken"`
}

type loginData struct {
	Login struct {
		Typename         string `json:"__typename"`
		UserSessionToken string `json:"userSessionToken"`
		OTPToken         string `json:"otpToken"`
	} `json:"login"`
}

type loginOTPData struct {
	LoginWithOTP struct {
		UserSessionToken string `json:"userSessionToken"`
	} `json:"loginWithOTP"`
}

// ensureCSRF populates csrfToken/appSessionToken if missing. Caller holds c.mu.
func (c *LiveClient) ensureCSRF(ctx context.Context) error {
	if c.csrfToken != "" && c.appSessionToken != "" {
		return nil
	}
	data, err := doGraphQL[createCSRFData](ctx, c, graphQLRequest{
		OperationName: "CreateCSRFToken",
		Query:         qCreateCSRF,
		Variables:     struct{}{},
	}, nil)
	if err != nil {
		return fmt.Errorf("CreateCSRFToken: %w", err)
	}
	c.csrfToken = data.CreateCsrfToken.CSRFToken
	c.appSessionToken = data.CreateCsrfToken.AppSessionToken
	if c.csrfToken == "" || c.appSessionToken == "" {
		return errors.New("CreateCSRFToken: empty token in response")
	}
	return nil
}

// Login performs the email/password → MFA dance. See ErrMFARequired for
// the two-call flow.
func (c *LiveClient) Login(ctx context.Context, creds Credentials) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Login is user-blocking — the UI sits on the spinner. Promote
	// to the priority token bucket so a reconnect storm in the
	// main class can't lock new users out.
	ctx = WithPriority(ctx)

	// A user with a flagged needs_reauth state is the exact case
	// Login exists to resolve — let the calls below proceed even
	// when checkUpstream would otherwise short-circuit. The flag
	// clears on successful Login (via clearNeedsReauth at the end
	// of the OTP / password leg), or stays set when the upstream
	// rejects the new credentials too.
	ctx = withBypassReauth(ctx)

	if err := c.ensureCSRF(ctx); err != nil {
		return err
	}

	// Second-step: caller already saw ErrMFARequired, now submitting OTP.
	if creds.OTP != "" && c.pendingOTPToken != "" {
		email := creds.Email
		if email == "" {
			email = c.pendingOTPEmail
		}
		data, err := doGraphQL[loginOTPData](ctx, c, graphQLRequest{
			OperationName: "LoginWithOTP",
			Query:         qLoginOTP,
			Variables: map[string]any{
				"email":    email,
				"otpCode":  creds.OTP,
				"otpToken": c.pendingOTPToken,
			},
		}, map[string]string{
			"a-sess":     c.appSessionToken,
			"csrf-token": c.csrfToken,
		})
		if err != nil {
			return fmt.Errorf("LoginWithOTP: %w", err)
		}
		if data.LoginWithOTP.UserSessionToken == "" {
			return errors.New("LoginWithOTP: empty userSessionToken")
		}
		c.userSessionToken = data.LoginWithOTP.UserSessionToken
		c.email = email
		c.pendingOTPToken = ""
		c.pendingOTPEmail = ""
		c.authenticatedAt = time.Now()
		c.signalAuthReadyLocked()
		c.clearNeedsReauth(ctx)
		return nil
	}

	// First-step: email + password.
	if creds.Email == "" || creds.Password == "" {
		return errors.New("Login: Email and Password are required")
	}
	data, err := doGraphQL[loginData](ctx, c, graphQLRequest{
		OperationName: "Login",
		Query:         qLogin,
		Variables: map[string]any{
			"email":    creds.Email,
			"password": creds.Password,
		},
	}, map[string]string{
		"a-sess":     c.appSessionToken,
		"csrf-token": c.csrfToken,
	})
	if err != nil {
		return fmt.Errorf("Login: %w", err)
	}
	switch data.Login.Typename {
	case "MobileLoginResponse":
		if data.Login.UserSessionToken == "" {
			return errors.New("Login: empty userSessionToken")
		}
		c.userSessionToken = data.Login.UserSessionToken
		c.email = creds.Email
		c.authenticatedAt = time.Now()
		c.signalAuthReadyLocked()
		c.clearNeedsReauth(ctx)
		return nil
	case "MobileMFALoginResponse":
		c.pendingOTPToken = data.Login.OTPToken
		c.pendingOTPEmail = creds.Email
		return ErrMFARequired
	default:
		return fmt.Errorf("Login: unexpected response __typename %q", data.Login.Typename)
	}
}

// authHeaders builds the a-sess / u-sess / csrf-token triple. Caller holds c.mu.
func (c *LiveClient) authHeaders() map[string]string {
	return map[string]string{
		"a-sess":     c.appSessionToken,
		"u-sess":     c.userSessionToken,
		"csrf-token": c.csrfToken,
	}
}

// ----- Data queries --------------------------------------------------

// qUser is a trimmed getUserInfo selecting only the fields Rivolt uses.
const qUser = `query getUserInfo {
  currentUser {
    __typename
    id
    firstName
    lastName
    email
    vehicles {
      __typename
      id
      name
      vin
      vehicle {
        __typename
        model
        make
        modelYear
        mobileConfiguration {
          __typename
          trimOption { __typename optionId optionName }
        }
      }
    }
  }
}`

type userData struct {
	CurrentUser struct {
		ID        string `json:"id"`
		FirstName string `json:"firstName"`
		LastName  string `json:"lastName"`
		Email     string `json:"email"`
		Vehicles  []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			VIN     string `json:"vin"`
			Vehicle struct {
				Model               string `json:"model"`
				Make                string `json:"make"`
				ModelYear           int    `json:"modelYear"`
				MobileConfiguration struct {
					TrimOption struct {
						OptionID   string `json:"optionId"`
						OptionName string `json:"optionName"`
					} `json:"trimOption"`
				} `json:"mobileConfiguration"`
			} `json:"vehicle"`
		} `json:"vehicles"`
	} `json:"currentUser"`
}

// qSupportedFeatures mirrors the Rivian app's SupportedFeatures
// operation verbatim (recovered from the 3.13.x APK). It returns, per
// vehicle on the account, the capability list the app uses to decide
// which telemetry/command paths a given vehicle supports. Parallax
// vehicle-state (the RVM feed that carries dynamics.vehicle.gnss) is
// gated on the feature named "PX_STATE_ALL" reporting status
// "AVAILABLE"; anything else (NOT_AVAILABLE / UNAVAILABLE /
// UPDATE_FIRMWARE) means the app falls back to the legacy JSON feed.
const qSupportedFeatures = `query SupportedFeatures { currentUser { vehicles { id vehicle { vehicleState { supportedFeatures { name status } } } } } }`

// FeatureParallaxVehicleState is the API `name` value for the *full*
// Parallax vehicle-state migration — replacing legacy vehicleState with
// Parallax RVMs wholesale. The app models it as the enum
// PARALLAX_VEHICLE_STATE; the wire value is "PX_STATE_ALL". Not required
// for consuming a single topic (see FeatureConnectivityParallax): a
// vehicle streams dynamics.vehicle.gnss with this absent.
const FeatureParallaxVehicleState = "PX_STATE_ALL"

// FeatureConnectivityParallax is the API `name` value gating whether a
// vehicle does Parallax connectivity at all. This is the right gate for
// cherry-picking individual Parallax topics (e.g. dynamics.vehicle.gnss
// for GPS): AVAILABLE means the topics stream, even when the full
// vehicle-state migration (PX_STATE_ALL) hasn't been enabled.
const FeatureConnectivityParallax = "VEHICLE_CONNECTIVITY_PARALLAX"

// FeatureStatusAvailable is the only supportedFeatures status the app
// treats as "on" (per UserVehicleKt.isFeatureSupported).
const FeatureStatusAvailable = "AVAILABLE"

type supportedFeaturesData struct {
	CurrentUser struct {
		Vehicles []struct {
			ID      string `json:"id"`
			Vehicle struct {
				VehicleState struct {
					SupportedFeatures []struct {
						Name   string `json:"name"`
						Status string `json:"status"`
					} `json:"supportedFeatures"`
				} `json:"vehicleState"`
			} `json:"vehicle"`
		} `json:"vehicles"`
	} `json:"currentUser"`
}

// SupportedFeatures returns the capability map for every vehicle on the
// authenticated account: vehicleID -> (feature name -> status). Backed
// by the same gateway endpoint as vehicleState. Callers typically look
// up one vehicle and one feature (see VehicleSupportsParallaxState).
func (c *LiveClient) SupportedFeatures(ctx context.Context) (map[string]map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.userSessionToken == "" {
		return nil, ErrNotAuthenticated
	}
	data, err := doGraphQL[supportedFeaturesData](ctx, c, graphQLRequest{
		OperationName: "SupportedFeatures",
		Query:         qSupportedFeatures,
		Variables:     struct{}{},
	}, c.authHeaders())
	if err != nil {
		return nil, fmt.Errorf("SupportedFeatures: %w", err)
	}
	out := make(map[string]map[string]string, len(data.CurrentUser.Vehicles))
	for _, v := range data.CurrentUser.Vehicles {
		feats := make(map[string]string, len(v.Vehicle.VehicleState.SupportedFeatures))
		for _, f := range v.Vehicle.VehicleState.SupportedFeatures {
			feats[f.Name] = f.Status
		}
		out[v.ID] = feats
	}
	return out, nil
}

// VehicleSupportsParallax reports whether the given vehicle can stream
// Parallax topics at all (VEHICLE_CONNECTIVITY_PARALLAX = AVAILABLE) —
// the gate for cherry-picking individual topics like the gnss GPS feed.
// This is deliberately NOT the full-migration PX_STATE_ALL capability. A
// vehicle missing from the response, or reporting any other status,
// returns false.
func (c *LiveClient) VehicleSupportsParallax(ctx context.Context, vehicleID string) (bool, error) {
	all, err := c.SupportedFeatures(ctx)
	if err != nil {
		return false, err
	}
	return all[vehicleID][FeatureConnectivityParallax] == FeatureStatusAvailable, nil
}

// RefreshSession forces a fresh a-sess/csrf pair and then probes the
// account with a real authenticated call (getUserInfo via Vehicles).
// It's the manual counterpart to the auto-heal in doGraphQL: an admin
// can trigger it for a user stuck on needs_reauth to see whether the
// session is salvageable (stale csrf) or genuinely dead (expired
// u-sess, which no refresh can fix). Returns nil when the probe
// succeeds — the caller then clears needs_reauth.
func (c *LiveClient) RefreshSession(ctx context.Context) error {
	c.mu.Lock()
	if c.userSessionToken == "" {
		c.mu.Unlock()
		return ErrNotAuthenticated
	}
	// bypassReauth so a probe failure during this deliberate repair
	// doesn't re-arm the flag before the caller decides what to do.
	ctx = withBypassReauth(ctx)
	if err := c.forceRefreshCSRFLocked(ctx); err != nil {
		c.mu.Unlock()
		return fmt.Errorf("refresh csrf: %w", err)
	}
	c.mu.Unlock()
	// Vehicles re-locks; the probe confirms u-sess is still accepted
	// with the freshly minted a-sess/csrf.
	if _, err := c.Vehicles(ctx); err != nil {
		return err
	}
	return nil
}

// Vehicles lists the vehicles on the authenticated account.
func (c *LiveClient) Vehicles(ctx context.Context) ([]Vehicle, error) {
	headers, err := c.sessionHeaders()
	if err != nil {
		return nil, err
	}
	data, err := doGraphQLDetached[userData](ctx, c, graphQLRequest{
		OperationName: "getUserInfo",
		Query:         qUser,
		Variables:     struct{}{},
	}, headers)
	if err != nil {
		return nil, fmt.Errorf("getUserInfo: %w", err)
	}
	out := make([]Vehicle, 0, len(data.CurrentUser.Vehicles))
	for _, v := range data.CurrentUser.Vehicles {
		veh := Vehicle{
			ID:        v.ID,
			VIN:       v.VIN,
			Name:      v.Name,
			Model:     v.Vehicle.Model,
			Make:      v.Vehicle.Make,
			ModelYear: v.Vehicle.ModelYear,
			TrimID:    v.Vehicle.MobileConfiguration.TrimOption.OptionID,
			TrimName:  v.Vehicle.MobileConfiguration.TrimOption.OptionName,
		}
		veh.PackKWh = InferPackKWh(veh.Model, veh.TrimID, veh.ModelYear)
		out = append(out, veh)
	}
	return out, nil
}

// qVehicleState pulls the dashboard subset of vehicleState (~50 fields).
// Field names from home-assistant-rivian's entity map.
const qVehicleState = `query GetVehicleState($vehicleID: String!) {
  vehicleState(id: $vehicleID) {
    __typename
    gnssLocation { latitude longitude timeStamp }
    gnssSpeed { value }
    gnssBearing { value }
    gnssAltitude { value }
    batteryLevel { value }
    batteryCapacity { value }
    distanceToEmpty { value }
    vehicleMileage { value }
    gearStatus { value }
    driveMode { value }
    chargerState { value }
    chargerStatus { value }
    batteryLimit { value }
    chargePortState { value }
    remoteChargingAvailable { value }
    cabinClimateInteriorTemperature { value }
    cabinPreconditioningStatus { value }
    powerState { value }
    alarmSoundStatus { value }
    twelveVoltBatteryHealth { value }
    wiperFluidState { value }
    otaCurrentVersion { value }
    otaAvailableVersion { value }
    otaStatus { value }
    otaInstallProgress { value }
    tirePressureStatusFrontLeft { value }
    tirePressureStatusFrontRight { value }
    tirePressureStatusRearLeft { value }
    tirePressureStatusRearRight { value }
    doorFrontLeftClosed { value }
    doorFrontRightClosed { value }
    doorRearLeftClosed { value }
    doorRearRightClosed { value }
    closureFrunkClosed { value }
    closureLiftgateClosed { value }
    closureTailgateClosed { value }
    closureTonneauClosed { value }
    doorFrontLeftLocked { value }
    doorFrontRightLocked { value }
    doorRearLeftLocked { value }
    doorRearRightLocked { value }
    closureFrunkLocked { value }
    closureLiftgateLocked { value }
    closureTonneauLocked { value }
    closureTailgateLocked { value }
    closureSideBinLeftLocked { value }
    closureSideBinRightLocked { value }
  }
}`

type vsValue[T any] struct {
	Value     T      `json:"value"`
	TimeStamp string `json:"timeStamp"`
}

// permissiveString accepts string|number|bool|null and stores it as text,
// so a single Rivian schema flip can't blow up the whole decode.
type permissiveString string

func (p *permissiveString) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || string(b) == "null" {
		*p = ""
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*p = permissiveString(s)
		return nil
	}
	// Numbers, bools, everything else: store as the raw literal.
	*p = permissiveString(string(b))
	return nil
}

type vehicleStateData struct {
	VehicleState struct {
		GNSSLocation struct {
			Latitude  float64 `json:"latitude"`
			Longitude float64 `json:"longitude"`
			TimeStamp string  `json:"timeStamp"`
		} `json:"gnssLocation"`
		GNSSSpeed                       vsValue[float64]          `json:"gnssSpeed"`
		GNSSBearing                     vsValue[float64]          `json:"gnssBearing"`
		GNSSAltitude                    vsValue[float64]          `json:"gnssAltitude"`
		BatteryLevel                    vsValue[float64]          `json:"batteryLevel"`
		BatteryCapacity                 vsValue[float64]          `json:"batteryCapacity"`
		DistanceToEmpty                 vsValue[float64]          `json:"distanceToEmpty"`
		VehicleMileage                  vsValue[float64]          `json:"vehicleMileage"`
		GearStatus                      vsValue[permissiveString] `json:"gearStatus"`
		DriveMode                       vsValue[permissiveString] `json:"driveMode"`
		ChargerState                    vsValue[permissiveString] `json:"chargerState"`
		ChargerStatus                   vsValue[permissiveString] `json:"chargerStatus"`
		BatteryLimit                    vsValue[float64]          `json:"batteryLimit"`
		ChargePortState                 vsValue[permissiveString] `json:"chargePortState"`
		RemoteChargingAvailable         vsValue[permissiveString] `json:"remoteChargingAvailable"`
		CabinClimateInteriorTemperature vsValue[float64]          `json:"cabinClimateInteriorTemperature"`
		CabinPreconditioningStatus      vsValue[permissiveString] `json:"cabinPreconditioningStatus"`
		PowerState                      vsValue[permissiveString] `json:"powerState"`
		AlarmSoundStatus                vsValue[permissiveString] `json:"alarmSoundStatus"`
		TwelveVoltBatteryHealth         vsValue[permissiveString] `json:"twelveVoltBatteryHealth"`
		WiperFluidState                 vsValue[permissiveString] `json:"wiperFluidState"`
		OtaCurrentVersion               vsValue[permissiveString] `json:"otaCurrentVersion"`
		OtaAvailableVersion             vsValue[permissiveString] `json:"otaAvailableVersion"`
		OtaStatus                       vsValue[permissiveString] `json:"otaStatus"`
		OtaInstallProgress              vsValue[float64]          `json:"otaInstallProgress"`
		TirePressureFrontLeft           vsValue[float64]          `json:"tirePressureFrontLeft"`
		TirePressureFrontRight          vsValue[float64]          `json:"tirePressureFrontRight"`
		TirePressureRearLeft            vsValue[float64]          `json:"tirePressureRearLeft"`
		TirePressureRearRight           vsValue[float64]          `json:"tirePressureRearRight"`
		TirePressureStatusFrontLeft     vsValue[permissiveString] `json:"tirePressureStatusFrontLeft"`
		TirePressureStatusFrontRight    vsValue[permissiveString] `json:"tirePressureStatusFrontRight"`
		TirePressureStatusRearLeft      vsValue[permissiveString] `json:"tirePressureStatusRearLeft"`
		TirePressureStatusRearRight     vsValue[permissiveString] `json:"tirePressureStatusRearRight"`
		// Closures: "open" | "closed" | "".
		DoorFrontLeftClosed   vsValue[permissiveString] `json:"doorFrontLeftClosed"`
		DoorFrontRightClosed  vsValue[permissiveString] `json:"doorFrontRightClosed"`
		DoorRearLeftClosed    vsValue[permissiveString] `json:"doorRearLeftClosed"`
		DoorRearRightClosed   vsValue[permissiveString] `json:"doorRearRightClosed"`
		ClosureFrunkClosed    vsValue[permissiveString] `json:"closureFrunkClosed"`
		ClosureLiftgateClosed vsValue[permissiveString] `json:"closureLiftgateClosed"`
		ClosureTailgateClosed vsValue[permissiveString] `json:"closureTailgateClosed"`
		ClosureTonneauClosed  vsValue[permissiveString] `json:"closureTonneauClosed"`
		// Locks: "locked" | "unlocked" | "". Locked iff none report "unlocked".
		DoorFrontLeftLocked       vsValue[permissiveString] `json:"doorFrontLeftLocked"`
		DoorFrontRightLocked      vsValue[permissiveString] `json:"doorFrontRightLocked"`
		DoorRearLeftLocked        vsValue[permissiveString] `json:"doorRearLeftLocked"`
		DoorRearRightLocked       vsValue[permissiveString] `json:"doorRearRightLocked"`
		ClosureFrunkLocked        vsValue[permissiveString] `json:"closureFrunkLocked"`
		ClosureLiftgateLocked     vsValue[permissiveString] `json:"closureLiftgateLocked"`
		ClosureTonneauLocked      vsValue[permissiveString] `json:"closureTonneauLocked"`
		ClosureTailgateLocked     vsValue[permissiveString] `json:"closureTailgateLocked"`
		ClosureSideBinLeftLocked  vsValue[permissiveString] `json:"closureSideBinLeftLocked"`
		ClosureSideBinRightLocked vsValue[permissiveString] `json:"closureSideBinRightLocked"`
		// Charging-context fields surfaced on the live panel during
		// an active session. Subscription-only; the REST vehicleState
		// query doesn't return them populated.
		TimeToEndOfCharge               vsValue[float64]          `json:"timeToEndOfCharge"`
		ChargingTripTargetSoc           vsValue[float64]          `json:"chargingTripTargetSoc"`
		ChargingTripTargetMinsRemaining vsValue[float64]          `json:"chargingTripTargetMinsRemaining"`
		ChargerDerateStatus             vsValue[permissiveString] `json:"chargerDerateStatus"`
		ChargingDisabledAll             vsValue[permissiveString] `json:"chargingDisabledAll"`
		ChargingTimeEstimationValidity  vsValue[permissiveString] `json:"chargingTimeEstimationValidity"`
		// Driver identity + special-mode flags. Each surfaces as a
		// chip in LivePanel's header when populated.
		ActiveDriverName         vsValue[permissiveString] `json:"activeDriverName"`
		GearGuardLocked          vsValue[permissiveString] `json:"gearGuardLocked"`
		PetModeStatus            vsValue[permissiveString] `json:"petModeStatus"`
		PetModeTemperatureStatus vsValue[permissiveString] `json:"petModeTemperatureStatus"`
		CabinHoldStatus          vsValue[permissiveString] `json:"cabinHoldStatus"`
		// Window-closed states. Same "open"/"closed"/"" shape as doors.
		WindowFrontLeftClosed  vsValue[permissiveString] `json:"windowFrontLeftClosed"`
		WindowFrontRightClosed vsValue[permissiveString] `json:"windowFrontRightClosed"`
		WindowRearLeftClosed   vsValue[permissiveString] `json:"windowRearLeftClosed"`
		WindowRearRightClosed  vsValue[permissiveString] `json:"windowRearRightClosed"`
	} `json:"vehicleState"`
}

// StateRaw returns the decoded vehicleState as generic JSON for debugging.
func (c *LiveClient) StateRaw(ctx context.Context, vehicleID string) (map[string]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.userSessionToken == "" {
		return nil, ErrNotAuthenticated
	}
	if vehicleID == "" {
		return nil, errors.New("rivian: vehicleID is required")
	}
	data, err := doGraphQL[map[string]any](ctx, c, graphQLRequest{
		OperationName: "GetVehicleState",
		Query:         withPowerStateTS(qVehicleState),
		Variables:     map[string]any{"vehicleID": vehicleID},
	}, c.authHeaders())
	if err != nil {
		return nil, err
	}
	return data, nil
}

// DefaultChargingEndpoint hosts getLiveSessionHistory and friends.
const DefaultChargingEndpoint = "https://rivian.com/api/gql/chrg/user/graphql"

const qLiveSession = `query getLiveSessionHistory($vehicleId: ID!) {
  getLiveSessionHistory(vehicleId: $vehicleId) {
    __typename
    chargerId
    currentCurrency
    currentPrice
    isFreeSession
    isRivianCharger
    locationId
    startTime
    timeElapsed
    current { __typename value updatedAt }
    currentMiles { __typename value updatedAt }
    kilometersChargedPerHour { __typename value updatedAt }
    power { __typename value updatedAt }
    rangeAddedThisSession { __typename value updatedAt }
    soc { __typename value updatedAt }
    timeRemaining { __typename value updatedAt }
    totalChargedEnergy { __typename value updatedAt }
    vehicleChargerState { __typename value updatedAt }
  }
}`

// valueRecord wraps the {value, updatedAt} envelope on live-session scalars.
type valueRecord[T any] struct {
	Value     T      `json:"value"`
	UpdatedAt string `json:"updatedAt"`
}

type liveSessionData struct {
	GetLiveSessionHistory struct {
		ChargerId                *string              `json:"chargerId"`
		CurrentCurrency          *string              `json:"currentCurrency"`
		CurrentPrice             *string              `json:"currentPrice"`
		IsFreeSession            *bool                `json:"isFreeSession"`
		IsRivianCharger          *bool                `json:"isRivianCharger"`
		LocationId               *string              `json:"locationId"`
		StartTime                *string              `json:"startTime"`
		TimeElapsed              *string              `json:"timeElapsed"`
		Current                  valueRecord[float64] `json:"current"`
		CurrentMiles             valueRecord[float64] `json:"currentMiles"`
		KilometersChargedPerHour valueRecord[float64] `json:"kilometersChargedPerHour"`
		Power                    valueRecord[float64] `json:"power"`
		RangeAddedThisSession    valueRecord[float64] `json:"rangeAddedThisSession"`
		Soc                      valueRecord[float64] `json:"soc"`
		TimeRemaining            valueRecord[string]  `json:"timeRemaining"`
		TotalChargedEnergy       valueRecord[float64] `json:"totalChargedEnergy"`
		VehicleChargerState      valueRecord[string]  `json:"vehicleChargerState"`
	} `json:"getLiveSessionHistory"`
}

// LiveSession returns the in-progress charging session, or an inactive one.
func (c *LiveClient) LiveSession(ctx context.Context, vehicleID string) (*LiveSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.userSessionToken == "" {
		return nil, ErrNotAuthenticated
	}
	if vehicleID == "" {
		return nil, errors.New("rivian: vehicleID is required")
	}
	data, err := doGraphQLAt[liveSessionData](ctx, c, c.receiptsEndpoint(), graphQLRequest{
		OperationName: "getLiveSessionHistory",
		Query:         qLiveSession,
		Variables:     map[string]any{"vehicleId": vehicleID},
	}, c.authHeaders())
	if err != nil {
		return nil, fmt.Errorf("getLiveSessionHistory: %w", err)
	}
	d := data.GetLiveSessionHistory
	// Active iff charger state is charging_active or charging_connecting
	// (matches home-assistant-rivian).
	cs := strings.ToLower(strings.TrimSpace(d.VehicleChargerState.Value))
	active := cs == "charging_active" || cs == "charging_connecting"

	out := &LiveSession{
		At:                       time.Now().UTC(),
		VehicleID:                vehicleID,
		Active:                   active,
		VehicleChargerState:      d.VehicleChargerState.Value,
		PowerKW:                  d.Power.Value,
		KilometersChargedPerHour: d.KilometersChargedPerHour.Value,
		RangeAddedKm:             d.RangeAddedThisSession.Value,
		TotalChargedEnergyKWh:    d.TotalChargedEnergy.Value,
		SoCPct:                   d.Soc.Value,
	}
	if d.StartTime != nil {
		out.StartTime = *d.StartTime
	}
	if d.TimeElapsed != nil {
		// Stringified seconds count.
		if n, convErr := parseSecondsString(*d.TimeElapsed); convErr == nil {
			out.TimeElapsedSeconds = n
		}
	}
	if n, convErr := parseSecondsString(d.TimeRemaining.Value); convErr == nil {
		out.TimeRemainingSeconds = n
	}
	if d.CurrentPrice != nil {
		out.CurrentPrice = *d.CurrentPrice
	}
	if d.CurrentCurrency != nil {
		out.CurrentCurrency = *d.CurrentCurrency
	}
	if d.IsFreeSession != nil {
		out.IsFreeSession = *d.IsFreeSession
	}
	if d.IsRivianCharger != nil {
		out.IsRivianCharger = *d.IsRivianCharger
		out.RivianChargerKnown = true
	}
	return out, nil
}

func parseSecondsString(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	var n int64
	_, err := fmt.Sscanf(s, "%d", &n)
	return n, err
}

// ChargingSchemaProbe runs an introspection query against the charging
// endpoint, returning __schema.queryType.fields for diagnostics.
func (c *LiveClient) ChargingSchemaProbe(ctx context.Context) (map[string]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.userSessionToken == "" {
		return nil, ErrNotAuthenticated
	}
	const q = `query __Introspect {
  __schema {
    queryType {
      fields {
        name
        args { name type { name kind ofType { name kind } } }
        type { name kind ofType { name kind } }
      }
    }
  }
}`
	data, err := doGraphQLAt[map[string]any](ctx, c, c.receiptsEndpoint(), graphQLRequest{
		OperationName: "__Introspect",
		Query:         q,
	}, c.authHeaders())
	if err != nil {
		return nil, err
	}
	return data, nil
}

// ChargingFieldProbe fires a deliberately malformed query for diagnostics.
func (c *LiveClient) ChargingFieldProbe(ctx context.Context, field, vehicleID string) (map[string]any, error) {
	return c.ChargingFieldProbeWithSelection(ctx, field, vehicleID, "")
}

// ChargingFieldProbeWithSelection probes a field with a custom selection set.
func (c *LiveClient) ChargingFieldProbeWithSelection(ctx context.Context, field, vehicleID, selection string) (map[string]any, error) {
	if err := c.checkUpstream(ctx); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.userSessionToken == "" {
		return nil, ErrNotAuthenticated
	}
	if field == "" {
		return nil, errors.New("field required")
	}
	sel := selection
	if sel == "" {
		sel = "__typename"
	}
	q := fmt.Sprintf(`query Probe { %s { %s } }`, field, sel)
	vars := map[string]any{}
	if vehicleID != "" {
		q = fmt.Sprintf(`query Probe($vehicleId: ID!) { %s(vehicleId: $vehicleId) { %s } }`, field, sel)
		vars["vehicleId"] = vehicleID
	}
	// Raw POST so error bodies surface instead of being swallowed by doGraphQLAt.
	body, _ := json.Marshal(graphQLRequest{OperationName: "Probe", Query: q, Variables: vars})
	if err := checkPermit(ctx, "Probe"); err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.receiptsEndpoint(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	c.applyBaseHeaders(httpReq.Header)
	for k, v := range c.authHeaders() {
		if v != "" {
			httpReq.Header.Set(k, v)
		}
	}
	c.noteAction(vehicleID, "request", "Probe", field)
	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	var out map[string]any
	if jerr := json.Unmarshal(raw, &out); jerr != nil {
		return map[string]any{"status": resp.StatusCode, "raw": string(raw)}, nil
	}
	out["_status"] = resp.StatusCode
	return out, nil
}

// State returns the current vehicle snapshot. Battery %, distances km, temps °C.
func (c *LiveClient) State(ctx context.Context, vehicleID string) (*State, error) {
	headers, err := c.sessionHeaders()
	if err != nil {
		return nil, err
	}
	if vehicleID == "" {
		return nil, errors.New("rivian: vehicleID is required")
	}
	data, err := doGraphQLDetached[vehicleStateData](ctx, c, graphQLRequest{
		OperationName: "GetVehicleState",
		Query:         withPowerStateTS(qVehicleState),
		Variables:     map[string]any{"vehicleID": vehicleID},
	}, headers)
	if err != nil {
		return nil, fmt.Errorf("GetVehicleState: %w", err)
	}
	vs := data.VehicleState
	// At = wall clock when this snapshot was assembled. The GNSS
	// timestamp is the GPS fix age (parking garage, sleeping car
	// etc. can leave it hours stale) and is preserved separately
	// in LocationFixAt for diagnostic use only.
	at := time.Now().UTC()
	fixAt := parseGNSSFixTime(vs.GNSSLocation.TimeStamp)
	ps := func(s permissiveString) string { return string(s) }
	return &State{
		At:                 at,
		LocationFixAt:      fixAt,
		VehicleID:          vehicleID,
		BatteryLevelPct:    vs.BatteryLevel.Value,
		BatteryCapacityKWh: vs.BatteryCapacity.Value,
		DistanceToEmpty:    vs.DistanceToEmpty.Value,
		// vehicleMileage is in meters.
		OdometerKm:   vs.VehicleMileage.Value / 1000,
		Gear:         normalizeGear(ps(vs.GearStatus.Value)),
		DriveMode:    ps(vs.DriveMode.Value),
		ChargerState: ps(vs.ChargerState.Value),
		// Live kW is on the charging endpoint, not vehicleState.
		ChargerPowerKW:          0,
		ChargeTargetPct:         vs.BatteryLimit.Value,
		ChargerStatus:           ps(vs.ChargerStatus.Value),
		ChargePortState:         ps(vs.ChargePortState.Value),
		RemoteChargingAvailable: ps(vs.RemoteChargingAvailable.Value),
		Latitude:                vs.GNSSLocation.Latitude,
		Longitude:               vs.GNSSLocation.Longitude,
		// gnssSpeed is m/s; convert to kph at the boundary.
		SpeedKph:   vs.GNSSSpeed.Value * 3.6,
		HeadingDeg: vs.GNSSBearing.Value,
		AltitudeM:  vs.GNSSAltitude.Value,
		Locked: aggregateLocked(
			ps(vs.DoorFrontLeftLocked.Value),
			ps(vs.DoorFrontRightLocked.Value),
			ps(vs.DoorRearLeftLocked.Value),
			ps(vs.DoorRearRightLocked.Value),
			ps(vs.ClosureFrunkLocked.Value),
			ps(vs.ClosureLiftgateLocked.Value),
			ps(vs.ClosureTonneauLocked.Value),
			ps(vs.ClosureTailgateLocked.Value),
			ps(vs.ClosureSideBinLeftLocked.Value),
			ps(vs.ClosureSideBinRightLocked.Value),
		),
		DoorsClosed: aggregateClosed(
			ps(vs.DoorFrontLeftClosed.Value),
			ps(vs.DoorFrontRightClosed.Value),
			ps(vs.DoorRearLeftClosed.Value),
			ps(vs.DoorRearRightClosed.Value),
		),
		FrunkClosed:                isClosed(ps(vs.ClosureFrunkClosed.Value)),
		LiftgateClosed:             isClosed(ps(vs.ClosureLiftgateClosed.Value)),
		TailgateClosed:             isClosed(ps(vs.ClosureTailgateClosed.Value)),
		TonneauClosed:              isClosed(ps(vs.ClosureTonneauClosed.Value)),
		CabinTempC:                 vs.CabinClimateInteriorTemperature.Value,
		OutsideTempC:               0,
		CabinPreconditioningStatus: ps(vs.CabinPreconditioningStatus.Value),
		PowerState:                 strings.ToLower(strings.TrimSpace(ps(vs.PowerState.Value))),
		PowerStateAt:               parseGNSSFixTime(vs.PowerState.TimeStamp),
		AlarmSoundStatus:           ps(vs.AlarmSoundStatus.Value),
		TwelveVoltBatteryHealth:    ps(vs.TwelveVoltBatteryHealth.Value),
		WiperFluidState:            ps(vs.WiperFluidState.Value),
		OtaCurrentVersion:          ps(vs.OtaCurrentVersion.Value),
		OtaAvailableVersion:        ps(vs.OtaAvailableVersion.Value),
		OtaStatus:                  ps(vs.OtaStatus.Value),
		OtaInstallProgress:         vs.OtaInstallProgress.Value,
		TirePressureFLBar:          vs.TirePressureFrontLeft.Value,
		TirePressureFRBar:          vs.TirePressureFrontRight.Value,
		TirePressureRLBar:          vs.TirePressureRearLeft.Value,
		TirePressureRRBar:          vs.TirePressureRearRight.Value,
		TirePressureStatusFL:       ps(vs.TirePressureStatusFrontLeft.Value),
		TirePressureStatusFR:       ps(vs.TirePressureStatusFrontRight.Value),
		TirePressureStatusRL:       ps(vs.TirePressureStatusRearLeft.Value),
		TirePressureStatusRR:       ps(vs.TirePressureStatusRearRight.Value),
		// Charging-context + driver + special-mode + windows are
		// subscription-only. The REST vehicleState query above
		// doesn't return them populated; only stateFromVehicleStateData
		// (ws.go) sets them. Leaving zero here matches that.
	}, nil
}

// aggregateLocked: locked iff none of vs equals "unlocked". All-empty → locked.
func aggregateLocked(vs ...string) bool {
	for _, v := range vs {
		if strings.EqualFold(strings.TrimSpace(v), "unlocked") {
			return false
		}
	}
	return true
}

// aggregateClosed: closed iff none of vs equals "open".
func aggregateClosed(vs ...string) bool {
	for _, v := range vs {
		if strings.EqualFold(strings.TrimSpace(v), "open") {
			return false
		}
	}
	return true
}

// isClosed: empty → closed (trim lacks that panel).
func isClosed(v string) bool {
	return !strings.EqualFold(strings.TrimSpace(v), "open")
}

// normalizeGear maps gearStatus to the P/D/R/N contract.
func normalizeGear(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "park", "p":
		return "P"
	case "drive", "d":
		return "D"
	case "reverse", "r":
		return "R"
	case "neutral", "n":
		return "N"
	default:
		return ""
	}
}

// parseGNSSFixTime parses Rivian's GNSSLocation.TimeStamp into the
// timestamp of the last GPS fix. Returns the zero time on empty or
// malformed input \u2014 callers should check IsZero() before using it.
// Distinct from parseTimeOrNow because we never want to substitute
// time.Now() for a GPS fix age (a stale or missing fix is a real
// signal, not "now").
func parseGNSSFixTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// Compile-time assertion: LiveClient satisfies Client.
var _ Client = (*LiveClient)(nil)

// Session is the persistable subset of LiveClient state.
type Session struct {
	Email            string    `json:"email"`
	CSRFToken        string    `json:"csrf_token"`
	AppSessionToken  string    `json:"app_session_token"`
	UserSessionToken string    `json:"user_session_token"`
	AuthenticatedAt  time.Time `json:"authenticated_at"`
}

// Snapshot returns the current Session, or zero if not authenticated.
func (c *LiveClient) Snapshot() Session {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Session{
		Email:            c.email,
		CSRFToken:        c.csrfToken,
		AppSessionToken:  c.appSessionToken,
		UserSessionToken: c.userSessionToken,
		AuthenticatedAt:  c.authenticatedAt,
	}
}

// Restore hydrates the client from a Snapshot. No network I/O.
func (c *LiveClient) Restore(s Session) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.csrfToken = s.CSRFToken
	c.appSessionToken = s.AppSessionToken
	c.userSessionToken = s.UserSessionToken
	c.authenticatedAt = s.AuthenticatedAt
	c.email = s.Email
	c.pendingOTPEmail = ""
	c.pendingOTPToken = ""
	if c.userSessionToken != "" {
		c.signalAuthReadyLocked()
	}
}

// Zero wipes every credential the client holds (session, csrf and app-session tokens, a pending OTP challenge) and its auth-ready
// signal. Logout does not touch csrf and app-session; Zero is for a pod that gives up an account it no longer owns (single-owner M4-5),
// where nothing may be left behind. It stores nothing and raises no needs_reauth.
func (c *LiveClient) Zero() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.csrfToken = ""
	c.appSessionToken = ""
	c.userSessionToken = ""
	c.email = ""
	c.pendingOTPToken = ""
	c.pendingOTPEmail = ""
	c.authenticatedAt = time.Time{}
	c.resetAuthReadyLocked()
}

// PendingMFA is the in-flight OTP challenge, captured so a different
// pod than the one that ran the password leg can finish the second
// leg. The OTP submission replays the same csrf/appSession tokens and
// the server-issued otpToken; a pod that never saw the password leg
// has none of these in memory, so without sharing them the OTP lands
// on a pod that reports "no challenge in flight".
type PendingMFA struct {
	Email           string    `json:"email"`
	OTPToken        string    `json:"otp_token"`
	CSRFToken       string    `json:"csrf_token"`
	AppSessionToken string    `json:"app_session_token"`
	IssuedAt        time.Time `json:"issued_at"`
}

// PendingSnapshot returns the current OTP challenge, or false when no
// OTP submission is awaited. IssuedAt is left zero for the persistence
// layer to stamp.
func (c *LiveClient) PendingSnapshot() (PendingMFA, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pendingOTPToken == "" {
		return PendingMFA{}, false
	}
	return PendingMFA{
		Email:           c.pendingOTPEmail,
		OTPToken:        c.pendingOTPToken,
		CSRFToken:       c.csrfToken,
		AppSessionToken: c.appSessionToken,
	}, true
}

// RestorePending re-arms an OTP challenge captured by PendingSnapshot
// on another pod so this client can complete the second leg.
func (c *LiveClient) RestorePending(p PendingMFA) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pendingOTPEmail = p.Email
	c.pendingOTPToken = p.OTPToken
	if p.CSRFToken != "" {
		c.csrfToken = p.CSRFToken
	}
	if p.AppSessionToken != "" {
		c.appSessionToken = p.AppSessionToken
	}
}

// Authenticated reports whether a userSessionToken is set locally.
func (c *LiveClient) Authenticated() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.userSessionToken != ""
}

// Email returns the authenticated email, or "" if not logged in.
func (c *LiveClient) Email() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.email
}

// MFAPending reports whether Login is awaiting an OTP submission.
func (c *LiveClient) MFAPending() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pendingOTPToken != ""
}

// Logout clears session fields but keeps the CSRF token (it survives logout).
func (c *LiveClient) Logout() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.userSessionToken = ""
	c.email = ""
	c.pendingOTPToken = ""
	c.pendingOTPEmail = ""
	c.authenticatedAt = time.Time{}
	c.resetAuthReadyLocked()
}
