package email

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// fakeCounter records IncEmailSend calls so a test can assert
// the right (provider, status) pair fired.
type fakeCounter struct {
	mu      sync.Mutex
	entries []struct{ Provider, Status string }
}

func (c *fakeCounter) IncEmailSend(provider, status string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = append(c.entries, struct{ Provider, Status string }{provider, status})
}

func (c *fakeCounter) last() (string, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) == 0 {
		return "", ""
	}
	e := c.entries[len(c.entries)-1]
	return e.Provider, e.Status
}

// newTestClient builds a Client wired against an httptest server
// so a test can pin the response status without hitting Resend.
func newTestClient(t *testing.T, status int, body string, counter Counter) (*Client, *int32) {
	t.Helper()
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		// Token must be Bearer-formed for /emails — a test that
		// breaks the header would silently miss the upstream auth
		// surface, so assert on it.
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("Authorization header = %q, want Bearer test-key", got)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	c := New(Config{APIKey: "test-key", From: "Test <test@example.com>", Counter: counter})
	if c == nil {
		t.Fatal("New returned nil")
	}
	// Steer the client at the local httptest server. The base
	// field is package-private and that's intentional — tests are
	// the only legitimate caller.
	c.base = srv.URL
	return c, &calls
}

// TestSend_OkIncrementsCounter pins the happy-path:
// 2xx → counter "ok", error nil, exactly one upstream call.
func TestSend_OkIncrementsCounter(t *testing.T) {
	counter := &fakeCounter{}
	c, calls := newTestClient(t, 200, `{"id":"abc"}`, counter)
	err := c.Send(context.Background(), Message{
		To: "user@example.com", Subject: "hi", Text: "body",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := atomic.LoadInt32(calls); got != 1 {
		t.Errorf("upstream calls = %d, want 1", got)
	}
	prov, status := counter.last()
	if prov != "resend" || status != "ok" {
		t.Errorf("counter = (%q,%q), want (resend, ok)", prov, status)
	}
}

// TestSend_429IsRateLimited pins the alert seam. The cap-approaching
// rule fires on status="rate_limited" — any future refactor that
// downgrades a 429 to a generic "error" silently disarms that alert.
func TestSend_429IsRateLimited(t *testing.T) {
	counter := &fakeCounter{}
	c, _ := newTestClient(t, http.StatusTooManyRequests, "monthly cap", counter)
	err := c.Send(context.Background(), Message{To: "u@example.com", Subject: "s", Text: "b"})
	if err == nil {
		t.Fatal("Send should surface a non-2xx as error")
	}
	if !strings.Contains(err.Error(), "monthly cap") {
		t.Errorf("error body not surfaced: %v", err)
	}
	if prov, status := counter.last(); prov != "resend" || status != "rate_limited" {
		t.Errorf("counter = (%q,%q), want (resend, rate_limited)", prov, status)
	}
}

// TestSend_402IsRateLimited — same intent as 429, but Resend signals
// "you've hit your plan" with 402 Payment Required on some accounts.
// Both must map to status="rate_limited" so the alert catches either.
func TestSend_402IsRateLimited(t *testing.T) {
	counter := &fakeCounter{}
	c, _ := newTestClient(t, http.StatusPaymentRequired, "upgrade required", counter)
	_ = c.Send(context.Background(), Message{To: "u@example.com", Subject: "s", Text: "b"})
	if _, status := counter.last(); status != "rate_limited" {
		t.Errorf("counter status = %q, want rate_limited", status)
	}
}

// TestSend_5xxIsError covers the generic non-rate-limit failure path.
func TestSend_5xxIsError(t *testing.T) {
	counter := &fakeCounter{}
	c, _ := newTestClient(t, http.StatusInternalServerError, "internal", counter)
	if err := c.Send(context.Background(), Message{To: "u@example.com", Subject: "s", Text: "b"}); err == nil {
		t.Fatal("Send should return an error on 5xx")
	}
	if _, status := counter.last(); status != "error" {
		t.Errorf("counter status = %q, want error", status)
	}
}

// TestSend_NilClient asserts the nil-Client contract that callers
// (notifyAdmin etc.) rely on. Must return ErrNotConfigured and
// must not panic; metric increment is skipped (nothing to count).
func TestSend_NilClient(t *testing.T) {
	var c *Client
	err := c.Send(context.Background(), Message{To: "u@example.com", Subject: "s", Text: "b"})
	if err != ErrNotConfigured {
		t.Errorf("nil-client Send: got %v want ErrNotConfigured", err)
	}
}

// TestFromAddress pins the "Name <addr>" parser. notifyAdmin
// targets the bare email so the configured sender doubles as
// the admin inbox; a regression here would silently break the
// new-user-connected notification (the value would land as an
// invalid "Name <addr>" To: header).
func TestFromAddress(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Rivolt <hello@rivolt.dev>", "hello@rivolt.dev"},
		{"hello@rivolt.dev", "hello@rivolt.dev"},
		{"  Rivolt <hello@rivolt.dev>  ", "hello@rivolt.dev"},
		{"", ""},
	}
	for _, c := range cases {
		client := &Client{from: c.in}
		if got := client.FromAddress(); got != c.want {
			t.Errorf("FromAddress(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// Extra headers (List-Unsubscribe) are passed through Resend's
// `headers` object; a name or value with a line break is dropped so it
// can never inject another header.
func TestSend_PassesSafeHeaders(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(200)
	}))
	defer srv.Close()
	c := New(Config{APIKey: "test-key", From: "Rivolt <a@rivolt.dev>"})
	c.base = srv.URL
	err := c.Send(context.Background(), Message{To: "u@example.com", Subject: "s", Text: "t", Headers: map[string]string{
		"List-Unsubscribe":      "<https://x/u?t=1>",
		"List-Unsubscribe-Post": "List-Unsubscribe=One-Click",
		"X-Evil":                "a\r\nBcc: attacker@example.com",
		"Bad\nName":             "v",
	}})
	if err != nil {
		t.Fatal(err)
	}
	h, _ := got["headers"].(map[string]any)
	if h["List-Unsubscribe"] != "<https://x/u?t=1>" || h["List-Unsubscribe-Post"] != "List-Unsubscribe=One-Click" {
		t.Fatalf("headers = %v", h)
	}
	if _, bad := h["X-Evil"]; bad || len(h) != 2 {
		t.Fatalf("unsafe header passed: %v", h)
	}
	// No headers: the field is omitted.
	got = nil
	_ = c.Send(context.Background(), Message{To: "u@example.com", Subject: "s", Text: "t"})
	if _, has := got["headers"]; has {
		t.Fatalf("empty headers sent: %v", got)
	}
}

func TestSend_IdempotencyKeyHeader(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Idempotency-Key")
		w.WriteHeader(200)
	}))
	defer srv.Close()
	c := New(Config{APIKey: "k", From: "Rivolt <a@rivolt.dev>"})
	c.base = srv.URL
	if err := c.Send(context.Background(), Message{To: "u@example.com", Subject: "s", Text: "t", IdempotencyKey: "stm-abc"}); err != nil || got != "stm-abc" {
		t.Fatalf("key = %q (%v)", got, err)
	}
	got = "unchanged"
	_ = c.Send(context.Background(), Message{To: "u@example.com", Subject: "s", Text: "t"})
	if got != "" {
		t.Fatalf("a message without a key sent %q", got)
	}
}

// OperatorAddress is where operator notices go: the explicit
// OperatorNoticeTo when set (trimmed), else the From address.
func TestOperatorAddress(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"unset uses From", Config{APIKey: "k", From: "Rivolt <support@rivolt.dev>"}, "support@rivolt.dev"},
		{"set wins", Config{APIKey: "k", From: "Rivolt <support@rivolt.dev>", OperatorNoticeTo: "ops@example.org"}, "ops@example.org"},
		{"set is trimmed", Config{APIKey: "k", From: "Rivolt <support@rivolt.dev>", OperatorNoticeTo: " ops@example.org \n"}, "ops@example.org"},
		{"blank counts as unset", Config{APIKey: "k", From: "Rivolt <support@rivolt.dev>", OperatorNoticeTo: "  "}, "support@rivolt.dev"},
	}
	for _, c := range cases {
		if got := New(c.cfg).OperatorAddress(); got != c.want {
			t.Errorf("%s: OperatorAddress() = %q, want %q", c.name, got, c.want)
		}
	}
	var nilClient *Client
	if got := nilClient.OperatorAddress(); got != "" {
		t.Errorf("nil client: OperatorAddress() = %q, want empty", got)
	}
}

func TestSendRefusedWithoutTheLease(t *testing.T) {
	c, calls := newTestClient(t, 200, `{"id":"x"}`, nil)
	refuse := errors.New("not held")
	c.WithLease(func(context.Context) error { return refuse })
	err := c.Send(context.Background(), Message{To: "a@example.com", Subject: "s", Text: "t"})
	if !errors.Is(err, refuse) || atomic.LoadInt32(calls) != 0 {
		t.Fatalf("err=%v calls=%d: a refused send must not reach the provider", err, *calls)
	}
	c.WithLease(nil)
	if err := c.Send(context.Background(), Message{To: "a@example.com", Subject: "s", Text: "t"}); err != nil || atomic.LoadInt32(calls) != 1 {
		t.Fatalf("lease removed: err=%v calls=%d", err, *calls)
	}
	var nilClient *Client
	if nilClient.WithLease(nil) != nil {
		t.Error("WithLease on a nil client must stay nil")
	}
}
