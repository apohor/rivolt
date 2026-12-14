package rivian

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/coder/websocket"
)

// ErrorClass buckets every upstream failure into one of five
// categories. The classes drive very different downstream
// reactions: a Transient error should be retried with backoff; an
// Outage should be circuit-broken; RateLimited should back off
// globally; UserAction should raise the per-user needs_reauth flag
// and stop retrying for that user; Unknown is treated as
// Transient-with-a-logged-warning.
//
// This enum is the single biggest determinant of support load at
// scale. Misclassifying UserAction as Transient means retrying a
// bad-password response until Rivian locks the account;
// misclassifying RateLimited as Transient means a reconnect storm
// that makes the throttle worse.
type ErrorClass int

const (
	// ClassUnknown is the default for anything we haven't seen
	// enough of to pattern-match confidently. Callers should
	// treat it as Transient but log at WARN so repeated unknowns
	// become a signal to extend Classify.
	ClassUnknown ErrorClass = iota

	// ClassTransient is network flaps, 5xx from a healthy
	// upstream (503 during a deploy), context timeouts on a
	// single call. Retry with jittered backoff.
	ClassTransient

	// ClassOutage is sustained 5xx, DNS failure, connection
	// refused. Distinct from Transient only in degree; the
	// circuit breaker trips on repeated Outage within a window.
	ClassOutage

	// ClassRateLimited is 429 or a GraphQL error whose extension
	// code / message names a rate limit. Must never be retried
	// without honoring a global Redis token bucket.
	ClassRateLimited

	// ClassUserAction means the user has to do something before
	// their calls will succeed again — log back in, accept an
	// MFA challenge, or contact Rivian support. Retrying is
	// actively harmful: repeated bad-password attempts escalate
	// to account lockouts. Raises the per-user needs_reauth
	// flag and suppresses further calls for that user.
	ClassUserAction
)

// String returns a short label suitable for logs and metrics
// labels. Keep stable — dashboards and alerts key on these.
func (c ErrorClass) String() string {
	switch c {
	case ClassTransient:
		return "transient"
	case ClassOutage:
		return "outage"
	case ClassRateLimited:
		return "rate_limited"
	case ClassUserAction:
		return "user_action"
	default:
		return "unknown"
	}
}

// UpstreamError is the structured error every outbound Rivian
// call returns when the upstream rejects us. It wraps the
// underlying cause (so errors.Is / errors.As keep working with
// net.OpError, context.Canceled, etc.) and carries the extras
// that make the retry/needs_reauth logic trivial to write.
//
// The struct is deliberately public so the api layer can unwrap
// it and turn 429/ClassRateLimited into a 503-with-Retry-After,
// ClassUserAction into a 401 that tells the client to open the
// Settings → Rivian pane, etc. Stringer is suitable for logs.
type UpstreamError struct {
	Class      ErrorClass
	Op         string // GraphQL operationName, e.g. "Login"
	HTTPStatus int    // 0 when the error is pre-HTTP (network, marshal)
	ExtCode    string // GraphQL extensions.code, when present
	// Reason is a short human hint for the user-facing UI or for
	// logs. For ClassUserAction it lands in users.needs_reauth_reason.
	Reason string
	// Cause is the underlying error. Preserved so callers can
	// keep using errors.Is on standard sentinels.
	Cause error
}

// Error implements error. Format is terse on purpose; the Class
// and Op travel separately through structured logging. The
// wrapped Cause is included so string-matching tests and log
// scrapers that look for upstream GraphQL messages keep working.
func (e *UpstreamError) Error() string {
	prefix := "rivian"
	if e.Op != "" {
		prefix = "rivian " + e.Op
	}
	parts := []string{prefix, e.Class.String()}
	if e.HTTPStatus != 0 {
		parts = append(parts, fmt.Sprintf("HTTP %d", e.HTTPStatus))
	}
	if e.ExtCode != "" {
		parts = append(parts, "code="+e.ExtCode)
	}
	if e.Reason != "" {
		parts = append(parts, e.Reason)
	}
	if e.Cause != nil {
		parts = append(parts, e.Cause.Error())
	}
	return strings.Join(parts, ": ")
}

// Unwrap returns the underlying cause so errors.Is(err,
// context.Canceled), errors.Is(err, ErrUpstreamPaused), and
// similar continue to work through the UpstreamError wrapper.
func (e *UpstreamError) Unwrap() error { return e.Cause }

// ErrCode returns the GraphQL extensions.code of an upstream error (a short
// identifier such as "FORBIDDEN"), or "". It is only ever the code, never the
// error message, which can carry response text.
func ErrCode(err error) string {
	var ue *UpstreamError
	if errors.As(err, &ue) {
		return ue.ExtCode
	}
	return ""
}

// IsNotAvailable reports an upstream answer that says "not for this vehicle
// or account": a FORBIDDEN or not-found/unsupported code, or HTTP 403, 404,
// 405 or 501. It is an expected outcome (shared or authorized-driver
// accounts, a model without the feature), not a failure to retry daily.
func IsNotAvailable(err error) bool {
	var ue *UpstreamError
	if !errors.As(err, &ue) {
		return false
	}
	switch strings.ToUpper(ue.ExtCode) {
	case "FORBIDDEN", "NOT_FOUND", "NOT_IMPLEMENTED", "UNIMPLEMENTED", "UNSUPPORTED", "NOT_SUPPORTED":
		return true
	}
	switch ue.HTTPStatus {
	case 403, 404, 405, 501:
		return true
	}
	return false
}

// Describe renders an error for a log line or a stored last_error: for an
// upstream error only its classification (operation, HTTP status, class, the
// GraphQL code, our reason phrase), never the cause, which can carry a slice
// of a response body or Rivian's message text. Context and session errors
// keep their text, as do our own gates (rate limit, breaker, operator pause); anything else is
// "error" with the Go type of the root cause.
func Describe(err error) string {
	var ue *UpstreamError
	if errors.As(err, &ue) {
		return fmt.Sprintf("upstream %s http=%d class=%v code=%q reason=%q", ue.Op, ue.HTTPStatus, ue.Class, ue.ExtCode, ue.Reason)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrNeedsReauth) || errors.Is(err, ErrNotAuthenticated) || errors.Is(err, ErrRecordingPaused) {
		return err.Error()
	}
	// A WebSocket close: the code and the short close reason are what ops reads (1013, 4401, 4410, 4420), and the reason is a status phrase
	// of at most 123 bytes in the close frame, not response text.
	var ce websocket.CloseError
	if errors.As(err, &ce) {
		return fmt.Sprintf("ws close code=%d reason=%q", int(ce.Code), truncateRunes(ce.Reason, 64))
	}
	// A frame from the server that carried text: only the kind of frame, never the payload.
	var wte *wsTextError
	if errors.As(err, &wte) {
		if wte.code != "" {
			return fmt.Sprintf("%s code=%q", wte.kind, wte.code)
		}
		return wte.kind
	}
	var de *wsDialError
	if errors.As(err, &de) {
		if de.status != 0 {
			return fmt.Sprintf("ws dial http=%d", de.status)
		}
		return fmt.Sprintf("ws dial failed (%T)", rootCause(de.cause))
	}
	for _, fixed := range []error{errWSServerError, errWSUnauthenticated, errWSClosedBeforeAck, errWSAckTimeout,
		errWSMuxClosed, errWSNoConn, errWSCompleted, ErrLeaseLost} {
		if errors.Is(err, fixed) {
			return fixed.Error()
		}
	}
	var rl *ErrRateLimited
	if errors.As(err, &rl) {
		return "rate limited, retry after " + rl.RetryAfter.String()
	}
	if errors.Is(err, ErrUpstreamBreakerOpen) {
		return ErrUpstreamBreakerOpen.Error()
	}
	if errors.Is(err, ErrUpstreamPaused) {
		return ErrUpstreamPaused.Error()
	}
	// Anything else: only the Go type of the root cause (a *net.OpError, a *json.SyntaxError), never its
	// text, which can carry part of a response.
	return fmt.Sprintf("error (%T)", rootCause(err))
}

func rootCause(err error) error {
	root := err
	for {
		next := errors.Unwrap(root)
		if next == nil {
			return root
		}
		root = next
	}
}

// wsTextError is a subscription failure whose message carries text the server sent (GraphQL error messages, a connection_error payload).
// Error() keeps the full text for the stored charging-event ring; Describe renders only kind.
type wsTextError struct {
	kind string
	text string
	code string // GraphQL extensions.code of the first error that carried one; a classification, never message text
	base error  // optional sentinel that errors.Is must keep matching
}

// gqlErrCode returns the first extensions.code in errs, reduced to a short
// identifier: it stops at the first character that is not a letter, digit,
// "_" or "-" (so a code with a space or other text keeps only its first word)
// and at 40 characters. A server-chosen string that is itself one long token
// still passes, so this bounds the shape of the field, not what Rivian sends.
func gqlErrCode(errs []graphQLError) string {
	for _, e := range errs {
		if c := e.Extensions.Code; c != "" {
			out := make([]rune, 0, len(c))
			for _, r := range c {
				if len(out) == 40 {
					break
				}
				if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
					break
				}
				out = append(out, r)
			}
			return string(out)
		}
	}
	return ""
}

func (e *wsTextError) Error() string { return e.kind + ": " + e.text }
func (e *wsTextError) Unwrap() error { return e.base }

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// IsUpstream reports whether err is an *UpstreamError with the
// given class. Convenience for call sites that only care about
// one class (e.g. "is this a user-action? flip needs_reauth").
func IsUpstream(err error, class ErrorClass) bool {
	var ue *UpstreamError
	if !errors.As(err, &ue) {
		return false
	}
	return ue.Class == class
}

// ClassifyHTTP maps an HTTP status + optional response body
// fragment to an ErrorClass. Body is inspected only when the
// status alone is ambiguous (400 can be either user-action or
// transient depending on message).
//
// This is the narrow, pure-function seam so the classifier is
// trivially testable without a live gateway. doGraphQLAt calls
// it at one specific point in its pipeline.
func ClassifyHTTP(status int, body string) (ErrorClass, string) {
	switch {
	case status == 401 || status == 403:
		return ClassUserAction, statusReason(status, body)
	case status == 429:
		return ClassRateLimited, "rate limited"
	case status == 502 || status == 503 || status == 504:
		return ClassOutage, fmt.Sprintf("gateway %d", status)
	case status >= 500:
		return ClassOutage, fmt.Sprintf("server %d", status)
	case status == 400:
		// 400s from this gateway are usually malformed queries
		// (our bug), occasionally password-reject-before-MFA.
		// The body inspection below catches the user-action
		// variants; everything else is Transient so we retry
		// once and log — a real malformed-query bug will show
		// up as a repeated transient.
		if class, reason := classifyFromBody(body); class != ClassUnknown {
			return class, reason
		}
		return ClassTransient, "bad request"
	case status >= 400:
		// Other 4xx: default to UserAction so we don't retry
		// into an escalation. If we discover a retryable 4xx
		// later (409 conflict on some mutation, say) it moves
		// here explicitly.
		return ClassUserAction, statusReason(status, body)
	default:
		return ClassUnknown, ""
	}
}

// classifyFromBody inspects an error body for the telltale
// strings the Rivian gateway uses. It's deliberately liberal —
// false positives here raise needs_reauth unnecessarily, which
// is annoying but not dangerous; false negatives let us retry
// into a lockout, which is.
func classifyFromBody(body string) (ErrorClass, string) {
	if body == "" {
		return ClassUnknown, ""
	}
	lower := strings.ToLower(body)
	// User-action signals. All observed in real gateway
	// responses or in rivian-python-client's error handling.
	userActionMarkers := []struct {
		marker string
		reason string
	}{
		{"password", "password rejected"},
		{"credential", "credentials rejected"},
		{"unauthorized", "session expired"},
		{"unauthenticated", "session expired"},
		{"invalid_grant", "token revoked"},
		{"mfa", "MFA required"},
		{"otp_required", "MFA required"},
		{"account_locked", "account locked"},
		{"account locked", "account locked"},
		{"token expired", "token expired"},
	}
	for _, m := range userActionMarkers {
		if strings.Contains(lower, m.marker) {
			return ClassUserAction, m.reason
		}
	}
	// Rate-limit signals the body sometimes carries even when
	// the HTTP status is misleading (200 with a GraphQL error).
	if strings.Contains(lower, "rate limit") || strings.Contains(lower, "throttle") || strings.Contains(lower, "too many") {
		return ClassRateLimited, "rate limited"
	}
	return ClassUnknown, ""
}

// ClassifyNetwork maps a Go-side error from http.Client.Do,
// json.Unmarshal, or ctx cancellation into an ErrorClass. Called
// when the pipeline fails before we have an HTTP status to look
// at.
func ClassifyNetwork(err error) (ErrorClass, string) {
	if err == nil {
		return ClassUnknown, ""
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ClassTransient, "context canceled"
	}
	var nerr net.Error
	if errors.As(err, &nerr) {
		if nerr.Timeout() {
			return ClassTransient, "network timeout"
		}
		return ClassOutage, "network error"
	}
	// DNS lookup failures don't always satisfy net.Error, but
	// their messages are distinctive. Cheaper than importing a
	// resolver probe.
	msg := err.Error()
	if strings.Contains(msg, "no such host") || strings.Contains(msg, "connection refused") {
		return ClassOutage, "dns/connect"
	}
	return ClassUnknown, ""
}

// ClassifyGraphQL maps the first GraphQL error in a 200-OK
// response envelope to an ErrorClass. The gateway will happily
// return HTTP 200 with errors in the body — a password reject
// during Login looks exactly like this.
func ClassifyGraphQL(extCode, message string) (ErrorClass, string) {
	// Extension codes the gateway uses (observed via
	// rivian-python-client v2.2.0 mitm analysis + local testing).
	switch strings.ToUpper(extCode) {
	case "UNAUTHENTICATED", "UNAUTHORIZED", "TOKEN_EXPIRED", "SESSION_EXPIRED":
		return ClassUserAction, "session expired"
	case "INVALID_CREDENTIALS", "AUTHENTICATION_FAILED":
		return ClassUserAction, "credentials rejected"
	case "MFA_REQUIRED", "OTP_REQUIRED":
		return ClassUserAction, "MFA required"
	// RATE_LIMIT is the code the Rivian app itself knows (APK study, Nov 9); the others were seen elsewhere. The gateway signals throttling by
	// this code or a WebSocket close 1013, not by HTTP 429.
	case "RATE_LIMIT", "RATE_LIMITED", "THROTTLED", "TOO_MANY_REQUESTS":
		return ClassRateLimited, "rate limited"
	case "INTERNAL_SERVER_ERROR":
		return ClassOutage, "upstream internal error"
	}
	// Fall back to the same body scan used for HTTP bodies.
	if class, reason := classifyFromBody(message); class != ClassUnknown {
		return class, reason
	}
	return ClassUnknown, ""
}

// IsAuthFlavoredReason reports whether a UserAction reason names a
// real auth problem (expired session, rejected credentials, MFA
// challenge, locked account) versus a generic 4xx like "HTTP 404"
// or "HTTP 422" that ClassifyHTTP's catch-all also routes through
// ClassUserAction. Used to gate needs_reauth: a stray 404 should
// not poison the user's session, but a 401 should.
//
// Keep this aligned with the reasons emitted by classifyFromBody +
// statusReason for 401/403 + ClassifyGraphQL — every reason string
// any of those produce for ClassUserAction must appear here.
func IsAuthFlavoredReason(reason string) bool {
	switch reason {
	case "session expired",
		"password rejected",
		"credentials rejected",
		"token revoked",
		"token expired",
		"MFA required",
		"account locked",
		"forbidden":
		return true
	}
	return false
}

// forbiddenIsExpected lists the read-only operations for which Rivian answers
// "forbidden" to shared and authorized-driver accounts as a normal outcome
// (see IsNotAvailable): that answer says nothing about the session.
var forbiddenIsExpected = map[string]bool{
	"GetChargingSchedule": true,
	// The charger lookup (charger_lookup.go): a refusal leaves the charger unknown and says nothing about the session.
	"GetChargingSessionStatusByVehicleId": true,
	"ChargerDetails":                      true,
	"getOTAUpdateDetails":                 true,
}

// marksReauth reports whether a UserAction failure of operation op, with this
// reason, means the session needs the user's attention (needs_reauth, the
// email, parked monitoring). A "forbidden" from an operation that shared
// accounts are expected to be refused on does not.
func marksReauth(op, reason string) bool {
	if reason == "forbidden" && forbiddenIsExpected[op] {
		return false
	}
	return IsAuthFlavoredReason(reason)
}

// statusReason picks a stable short reason for HTTP-status-only
// classifications so needs_reauth_reason is human-readable in
// the users row.
func statusReason(status int, body string) string {
	if class, reason := classifyFromBody(body); class == ClassUserAction && reason != "" {
		return reason
	}
	switch status {
	case 401:
		return "session expired"
	case 403:
		return "forbidden"
	}
	return fmt.Sprintf("HTTP %d", status)
}
