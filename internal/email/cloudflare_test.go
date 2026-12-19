package email

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// newCFTestClient builds a cloudflare-provider Client aimed at an
// httptest server, with the handler returning the given status/body.
// It captures the last decoded request body and the request path.
func newCFTestClient(t *testing.T, status int, body string, counter Counter) (c *Client, calls *int32, lastBody *map[string]any, lastPath, lastAuth *string) {
	t.Helper()
	var n int32
	var decoded map[string]any
	var path, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&n, 1)
		path = r.URL.Path
		auth = r.Header.Get("Authorization")
		if r.Header.Get("Idempotency-Key") != "" {
			t.Errorf("Cloudflare send must not set Idempotency-Key, got %q", r.Header.Get("Idempotency-Key"))
		}
		_ = json.NewDecoder(r.Body).Decode(&decoded)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	cl := New(Config{Provider: ProviderCloudflare, CFAccountID: "acct123", CFAPIToken: "cf-token", From: "Rivolt <support@rivolt.dev>", Counter: counter})
	if cl == nil {
		t.Fatal("New(cloudflare) returned nil")
	}
	cl.cfBase = srv.URL
	return cl, &n, &decoded, &path, &auth
}

const cfOK = `{"success":true,"errors":[],"messages":[],"result":{"message_id":"<id@rivolt.dev>","delivered":["user@example.com"],"queued":[],"permanent_bounces":[],"suppressed_recipients":[]}}`

func TestCloudflareSend_OK(t *testing.T) {
	counter := &fakeCounter{}
	c, calls, body, path, auth := newCFTestClient(t, 200, cfOK, counter)
	err := c.Send(context.Background(), Message{To: "user@example.com", Subject: "hi", Text: "body", ReplyTo: "replies@rivolt.dev"})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := atomic.LoadInt32(calls); got != 1 {
		t.Errorf("upstream calls = %d, want 1", got)
	}
	if *path != "/accounts/acct123/email/sending/send" {
		t.Errorf("path = %q", *path)
	}
	if *auth != "Bearer cf-token" {
		t.Errorf("auth = %q, want Bearer cf-token", *auth)
	}
	if prov, status := counter.last(); prov != "cloudflare" || status != "ok" {
		t.Errorf("counter = (%q,%q), want (cloudflare, ok)", prov, status)
	}
	// from is an address object with the parsed display name.
	from, _ := (*body)["from"].(map[string]any)
	if from["address"] != "support@rivolt.dev" || from["name"] != "Rivolt" {
		t.Errorf("from = %v, want address support@rivolt.dev name Rivolt", from)
	}
	// to is an array; reply_to is an address object.
	to, _ := (*body)["to"].([]any)
	if len(to) != 1 || to[0] != "user@example.com" {
		t.Errorf("to = %v", (*body)["to"])
	}
	rt, _ := (*body)["reply_to"].(map[string]any)
	if rt["address"] != "replies@rivolt.dev" {
		t.Errorf("reply_to = %v", (*body)["reply_to"])
	}
	if (*body)["subject"] != "hi" || (*body)["text"] != "body" {
		t.Errorf("subject/text = %v / %v", (*body)["subject"], (*body)["text"])
	}
	// branding shell always fills html.
	if h, _ := (*body)["html"].(string); !strings.Contains(h, "body") {
		t.Errorf("html not branded from text: %q", h)
	}
}

func TestCloudflareSend_429IsRateLimited(t *testing.T) {
	counter := &fakeCounter{}
	c, _, _, _, _ := newCFTestClient(t, http.StatusTooManyRequests,
		`{"success":false,"errors":[{"code":10004,"message":"email.sending.error.throttled"}],"messages":[],"result":null}`, counter)
	if err := c.Send(context.Background(), Message{To: "u@example.com", Subject: "s", Text: "b"}); err == nil {
		t.Fatal("429 must be an error")
	}
	if _, status := counter.last(); status != "rate_limited" {
		t.Errorf("counter status = %q, want rate_limited", status)
	}
}

func TestCloudflareSend_4xxIsError(t *testing.T) {
	counter := &fakeCounter{}
	c, _, _, _, _ := newCFTestClient(t, http.StatusForbidden,
		`{"success":false,"errors":[{"code":10203,"message":"email.sending.error.email.sending_disabled"}],"messages":[],"result":null}`, counter)
	err := c.Send(context.Background(), Message{To: "u@example.com", Subject: "s", Text: "b"})
	if err == nil || !strings.Contains(err.Error(), "sending_disabled") {
		t.Fatalf("want sending_disabled error, got %v", err)
	}
	if _, status := counter.last(); status != "error" {
		t.Errorf("counter status = %q, want error", status)
	}
}

// A 200 whose envelope says success:false is still a failure.
func TestCloudflareSend_200SuccessFalseIsError(t *testing.T) {
	counter := &fakeCounter{}
	c, _, _, _, _ := newCFTestClient(t, 200,
		`{"success":false,"errors":[{"code":10205,"message":"email.sending.error.email.recipient_suppressed"}],"messages":[],"result":null}`, counter)
	err := c.Send(context.Background(), Message{To: "u@example.com", Subject: "s", Text: "b"})
	if err == nil || !strings.Contains(err.Error(), "recipient_suppressed") {
		t.Fatalf("want recipient_suppressed error, got %v", err)
	}
	if !errors.Is(err, ErrRecipientRefused) {
		t.Errorf("a suppressed recipient must wrap ErrRecipientRefused, got %v", err)
	}
	if _, status := counter.last(); status != "refused" {
		t.Errorf("counter status = %q, want refused", status)
	}
}

// A 200 success:true whose recipient permanently bounced or was
// suppressed is a non-delivery the caller must see.
func TestCloudflareSend_200BouncedIsError(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"permanent bounce", `{"success":true,"errors":[],"messages":[],"result":{"message_id":"<x>","delivered":[],"queued":[],"permanent_bounces":["u@example.com"],"suppressed_recipients":[]}}`},
		{"suppressed", `{"success":true,"errors":[],"messages":[],"result":{"message_id":"<x>","delivered":[],"queued":[],"permanent_bounces":[],"suppressed_recipients":["u@example.com"]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			counter := &fakeCounter{}
			c, _, _, _, _ := newCFTestClient(t, 200, tc.body, counter)
			if err := c.Send(context.Background(), Message{To: "u@example.com", Subject: "s", Text: "b"}); err == nil {
				t.Fatal("a non-delivered recipient must be an error")
			} else if !errors.Is(err, ErrRecipientRefused) {
				t.Errorf("want ErrRecipientRefused, got %v", err)
			}
			if _, status := counter.last(); status != "refused" {
				t.Errorf("counter status = %q, want refused", status)
			}
		})
	}
}

// New under the cloudflare provider needs From, CFAccountID and
// CFAPIToken; any missing one yields a nil (disabled) client, matching
// the optional-wiring contract.
func TestNewCloudflareRequiresCredentials(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		nil  bool
	}{
		{"all set", Config{Provider: ProviderCloudflare, From: "Rivolt <a@rivolt.dev>", CFAccountID: "a", CFAPIToken: "t"}, false},
		{"no token", Config{Provider: ProviderCloudflare, From: "Rivolt <a@rivolt.dev>", CFAccountID: "a"}, true},
		{"no account", Config{Provider: ProviderCloudflare, From: "Rivolt <a@rivolt.dev>", CFAPIToken: "t"}, true},
		{"no from", Config{Provider: ProviderCloudflare, CFAccountID: "a", CFAPIToken: "t"}, true},
		// A resend key alone does not enable the cloudflare provider.
		{"resend key only", Config{Provider: ProviderCloudflare, From: "Rivolt <a@rivolt.dev>", APIKey: "rk"}, true},
	}
	for _, tc := range cases {
		got := New(tc.cfg)
		if (got == nil) != tc.nil {
			t.Errorf("%s: New nil=%v, want nil=%v", tc.name, got == nil, tc.nil)
		}
		if got != nil && got.provider != ProviderCloudflare {
			t.Errorf("%s: provider = %q", tc.name, got.provider)
		}
	}
}

// An unknown or empty provider falls back to Resend.
func TestNewProviderFallback(t *testing.T) {
	for _, p := range []string{"", "RESEND", "bogus", "resend"} {
		c := New(Config{Provider: p, From: "Rivolt <a@rivolt.dev>", APIKey: "rk"})
		if c == nil || c.provider != ProviderResend {
			t.Errorf("provider %q: got %v", p, c)
		}
	}
	// A bogus provider with only cloudflare creds (no resend key) is nil.
	if New(Config{Provider: "bogus", From: "Rivolt <a@rivolt.dev>", CFAccountID: "a", CFAPIToken: "t"}) != nil {
		t.Error("bogus provider must fall to resend and need APIKey")
	}
}

func TestSplitFrom(t *testing.T) {
	cases := []struct{ in, addr, name string }{
		{"Rivolt <support@rivolt.dev>", "support@rivolt.dev", "Rivolt"},
		{"support@rivolt.dev", "support@rivolt.dev", ""},
		{`"Rivolt Support" <a@b.c>`, "a@b.c", "Rivolt Support"},
		{"  Rivolt <a@b.c>  ", "a@b.c", "Rivolt"},
	}
	for _, c := range cases {
		a, n := splitFrom(c.in)
		if a != c.addr || n != c.name {
			t.Errorf("splitFrom(%q) = (%q,%q), want (%q,%q)", c.in, a, n, c.addr, c.name)
		}
	}
}

// The documented 400/10205 answer (suppressed recipient, Drop suppressed
// recipients off) is refused too; 429 and 5xx stay plain, retryable errors.
func TestCloudflareSend_RefusedVersusTransient(t *testing.T) {
	suppressed := `{"success":false,"errors":[{"code":10205,"message":"email.sending.error.email.recipient_suppressed"}],"messages":[],"result":null}`
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		refused bool
	}{
		{"400 suppressed", 400, suppressed, true},
		{"429 throttled", 429, `{"success":false,"errors":[{"code":10004,"message":"rate limited"}]}`, false},
		{"500 server", 500, `{"success":false,"errors":[{"code":10000,"message":"boom"}]}`, false},
		{"503 with the code is still transient", 503, suppressed, false},
		{"400 other", 400, `{"success":false,"errors":[{"code":10202,"message":"email.sending.error.email.invalid"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _, _, _ := newCFTestClient(t, tc.status, tc.body, &fakeCounter{})
			err := c.Send(context.Background(), Message{To: "u@example.com", Subject: "s", Text: "b"})
			if err == nil {
				t.Fatal("want an error")
			}
			if got := errors.Is(err, ErrRecipientRefused); got != tc.refused {
				t.Errorf("errors.Is(ErrRecipientRefused) = %v, want %v (%v)", got, tc.refused, err)
			}
		})
	}
}
