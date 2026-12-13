package rivian

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// The WebSocket paths log Describe(err): the close code and reason stay (ops reads them), server-sent text does not.
func TestDescribeWebSocketErrors(t *testing.T) {
	const secret = "SECRET-SERVER-TEXT"
	closeErr := fmt.Errorf("ws read: %w", websocket.CloseError{Code: websocket.StatusTryAgainLater, Reason: "slow down"})
	got := Describe(closeErr)
	for _, want := range []string{"code=1013", `reason="slow down"`} {
		if !strings.Contains(got, want) {
			t.Errorf("close: %q lacks %q", got, want)
		}
	}
	if got := Describe(websocket.CloseError{Code: 4410, Reason: strings.Repeat("x", 500)}); len(got) > 120 || !strings.Contains(got, "code=4410") {
		t.Errorf("long close reason not bounded: %q", got)
	}

	for name, err := range map[string]error{
		"server error frame": fmt.Errorf("%w: %s", errWSServerError, secret),
		"connection_error":   &wsTextError{kind: "ws connection_error", text: secret},
		"charging gql error": &wsTextError{kind: "ws charging-session subscription error", text: secret},
		"wrapped":            fmt.Errorf("outer: %w", &wsTextError{kind: "ws parallax subscription error", text: secret}),
	} {
		if got := Describe(err); strings.Contains(got, secret) || !strings.Contains(got, "ws") {
			t.Errorf("%s: Describe = %q", name, got)
		}
		if !strings.Contains(err.Error(), secret) {
			t.Errorf("%s: Error() should keep the text for the event ring", name)
		}
	}
	// An arbitrary error still describes as its Go type only.
	if got := Describe(errors.New(secret)); strings.Contains(got, secret) {
		t.Errorf("plain error leaked: %q", got)
	}
}

func TestDescribeKeepsOurFixedWebSocketText(t *testing.T) {
	for _, err := range []error{errWSCompleted, errWSAckTimeout, errWSMuxClosed, errWSClosedBeforeAck, errWSNoConn, ErrLeaseLost, errWSUnauthenticated,
		fmt.Errorf("wrapped: %w", errWSCompleted)} {
		if got := Describe(err); strings.HasPrefix(got, "error (") {
			t.Errorf("%v described as %q, want its own text", err, got)
		}
	}
	if got := Describe(&wsDialError{status: 429, cause: errors.New("SECRET: status code 101 but got 429")}); got != "ws dial http=429" {
		t.Errorf("dial with status: %q", got)
	}
	if got := Describe(&wsDialError{cause: errors.New("SECRET dial text")}); strings.Contains(got, "SECRET") || !strings.Contains(got, "ws dial") {
		t.Errorf("dial without status: %q", got)
	}
}

// A GraphQL error frame's extensions.code is logged (a classification), the message never is, and a hostile code is bounded.
func TestDescribeWSTextErrorCode(t *testing.T) {
	const secret = "VIN-5YJ-SECRET"
	var errs []graphQLError
	errs = append(errs, graphQLError{Message: secret})
	if got := gqlErrCode(errs); got != "" {
		t.Errorf("no code in the frame: %q", got)
	}
	errs = append(errs, graphQLError{Message: secret})
	errs[1].Extensions.Code = "FORBIDDEN"
	code := gqlErrCode(errs)
	if code != "FORBIDDEN" {
		t.Fatalf("code = %q", code)
	}
	got := Describe(&wsTextError{kind: "ws subscription error", text: secret, code: code})
	if got != `ws subscription error code="FORBIDDEN"` || strings.Contains(got, secret) {
		t.Errorf("Describe = %q", got)
	}
	if got := Describe(&wsTextError{kind: "ws subscription error", text: secret}); got != "ws subscription error" {
		t.Errorf("no code: %q", got)
	}
	var hostile graphQLError
	hostile.Extensions.Code = "FORBIDDEN user 00000000 " + strings.Repeat("Z", 100)
	if c := gqlErrCode([]graphQLError{hostile}); c != "FORBIDDEN" {
		t.Errorf("code with trailing text = %q, want the first word", c)
	}
	hostile.Extensions.Code = strings.Repeat("Z", 100)
	if c := gqlErrCode([]graphQLError{hostile}); len(c) != 40 {
		t.Errorf("long code not bounded: %q", c)
	}
}

// The drive-dynamics reconnect logic matches the sentinel through the text error.
func TestParallaxTextErrorStillMatchesSentinel(t *testing.T) {
	err := &wsTextError{kind: errParallaxSubscription.Error(), text: "x", base: errParallaxSubscription}
	if !errors.Is(err, errParallaxSubscription) {
		t.Fatal("errors.Is lost the sentinel")
	}
	if err.Error() != "parallax subscription error: x" {
		t.Errorf("text changed: %q", err.Error())
	}
}

func captureDefaultLog(t *testing.T) *syncBuf {
	t.Helper()
	var buf syncBuf
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// The close warning keeps the code and reason ops reads.
func TestNoteWSCloseLogsCodeAndReason(t *testing.T) {
	buf := captureDefaultLog(t)
	c := NewLive()
	c.noteWSClose(websocket.StatusTryAgainLater, fmt.Errorf("ws read: %w", websocket.CloseError{Code: websocket.StatusTryAgainLater, Reason: "slow down"}))
	out := buf.String()
	for _, want := range []string{"code=1013", "rate_limited", "slow down"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
}

// "rivian sub end" for a server error frame names the failure, not the payload.
func TestSubEndLogsKindNotServerPayload(t *testing.T) {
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
		_, data, err := c.Read(ctx) // subscribe
		if err != nil {
			return
		}
		var f struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(data, &f)
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"error","id":"`+f.ID+`","payload":[{"message":"SECRET-RIVIAN-TEXT"}]}`))
		<-ctx.Done()
	}))
	defer srv.Close()
	buf := captureDefaultLog(t)
	c := NewLive()
	c.userSessionToken = "u"
	c.wsEndpointOverride = "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := c.runGenericSubscription(ctx, "u", subParams{operationName: "VehicleState", query: "subscription{x}", vehicleID: "v"}, func(json.RawMessage) error { return nil })
	if err == nil {
		t.Fatal("want the server error")
	}
	out := buf.String()
	if !strings.Contains(out, "rivian sub end") || !strings.Contains(out, "ws server error") {
		t.Errorf("sub end line missing or unclear:\n%s", out)
	}
	if strings.Contains(out, "SECRET-RIVIAN-TEXT") {
		t.Errorf("sub end leaks the server payload:\n%s", out)
	}
}

// A GraphQL error frame on the VehicleState subscription logs its extensions.code in "rivian sub end", and never the message.
func TestVehicleStateSubEndLogsGraphQLCode(t *testing.T) {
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
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"next","id":"`+f.ID+`","payload":{"errors":[{"message":"SECRET-RIVIAN-TEXT","extensions":{"code":"FORBIDDEN"}}]}}`))
		<-ctx.Done()
	}))
	defer srv.Close()
	buf := captureDefaultLog(t)
	c := NewLive()
	c.userSessionToken = "u"
	c.wsEndpointOverride = "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.runSubscription(ctx, "v", "u", func(*State) {}); err == nil {
		t.Fatal("want the subscription error")
	}
	out := buf.String()
	if !strings.Contains(out, `ws subscription error code=\"FORBIDDEN\"`) {
		t.Errorf("sub end line lacks the code:\n%s", out)
	}
	if strings.Contains(out, "SECRET-RIVIAN-TEXT") {
		t.Errorf("sub end leaks the message:\n%s", out)
	}
}

// syncBuf is a bytes.Buffer safe for the logger goroutine and the test.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }
