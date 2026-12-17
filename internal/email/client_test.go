package email

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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

// Extra headers (List-Unsubscribe) are passed through the provider's
// `headers` object; a name or value with a line break is dropped so it
// can never inject another header.
func TestSend_PassesSafeHeaders(t *testing.T) {
	c, _, lastBody, _, _ := newCFTestClient(t, 200, `{"success":true}`, nil)
	err := c.Send(context.Background(), Message{To: "u@example.com", Subject: "s", Text: "t", Headers: map[string]string{
		"List-Unsubscribe":      "<https://x/u?t=1>",
		"List-Unsubscribe-Post": "List-Unsubscribe=One-Click",
		"X-Evil":                "a\r\nBcc: attacker@example.com",
		"Bad\nName":             "v",
	}})
	if err != nil {
		t.Fatal(err)
	}
	h, _ := (*lastBody)["headers"].(map[string]any)
	if h["List-Unsubscribe"] != "<https://x/u?t=1>" || h["List-Unsubscribe-Post"] != "List-Unsubscribe=One-Click" {
		t.Fatalf("headers = %v", h)
	}
	if _, bad := h["X-Evil"]; bad || len(h) != 2 {
		t.Fatalf("unsafe header passed: %v", h)
	}
	// No headers: the field is omitted.
	*lastBody = nil
	_ = c.Send(context.Background(), Message{To: "u@example.com", Subject: "s", Text: "t"})
	if _, has := (*lastBody)["headers"]; has {
		t.Fatalf("empty headers sent: %v", *lastBody)
	}
}

// OperatorAddress is where operator notices go: the explicit
// OperatorNoticeTo when set (trimmed), else the From address.
func TestOperatorAddress(t *testing.T) {
	base := func(extra Config) Config {
		extra.CFAccountID = "a"
		extra.CFAPIToken = "t"
		return extra
	}
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"unset uses From", base(Config{From: "Rivolt <support@rivolt.dev>"}), "support@rivolt.dev"},
		{"set wins", base(Config{From: "Rivolt <support@rivolt.dev>", OperatorNoticeTo: "ops@example.org"}), "ops@example.org"},
		{"set is trimmed", base(Config{From: "Rivolt <support@rivolt.dev>", OperatorNoticeTo: " ops@example.org \n"}), "ops@example.org"},
		{"blank counts as unset", base(Config{From: "Rivolt <support@rivolt.dev>", OperatorNoticeTo: "  "}), "support@rivolt.dev"},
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
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	t.Cleanup(srv.Close)
	c := New(Config{CFAccountID: "a", CFAPIToken: "t", From: "Rivolt <a@rivolt.dev>"})
	if c == nil {
		t.Fatal("New returned nil")
	}
	c.cfBase = srv.URL
	refuse := errors.New("not held")
	c.WithLease(func(context.Context) error { return refuse })
	err := c.Send(context.Background(), Message{To: "a@example.com", Subject: "s", Text: "t"})
	if !errors.Is(err, refuse) || atomic.LoadInt32(&calls) != 0 {
		t.Fatalf("err=%v calls=%d: a refused send must not reach the provider", err, calls)
	}
	c.WithLease(nil)
	if err := c.Send(context.Background(), Message{To: "a@example.com", Subject: "s", Text: "t"}); err != nil || atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("lease removed: err=%v calls=%d", err, calls)
	}
	var nilClient *Client
	if nilClient.WithLease(nil) != nil {
		t.Error("WithLease on a nil client must stay nil")
	}
}
