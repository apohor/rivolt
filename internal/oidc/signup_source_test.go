package oidc

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/apohor/rivolt/internal/signupsource"
)

const (
	testUAiPhone = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1"
	testUAMac    = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15"
)

// signInWith runs an Apple sign-in whose start carries srcCookie (the rivolt_src value, "" for none) and returns to ret; the callback
// is Apple's cross-site form POST with userAgent and, like a real one, no SameSite=Lax cookie.
func (h *appleHarness) signInWith(ret, srcCookie, userAgent string) *httptest.ResponseRecorder {
	h.t.Helper()
	h.fa.claims = map[string]any{"email": "ada@example.com", "email_verified": "true"}
	target := "/api/auth/oidc/apple/start"
	if ret != "" {
		target += "?return=" + url.QueryEscape(ret)
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if srcCookie != "" {
		req.AddCookie(&http.Cookie{Name: signupsource.CookieName, Value: srcCookie})
	}
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		h.t.Fatalf("start = %d", rec.Code)
	}
	var state *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == appleStateCookie {
			state = c
		}
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || state == nil {
		h.t.Fatalf("start: cookie %v, location %v", state, err)
	}
	h.fa.mu.Lock()
	h.fa.nonce = loc.Query().Get("nonce")
	h.fa.challenge = loc.Query().Get("code_challenge")
	h.fa.mu.Unlock()
	form := url.Values{"code": {"the-code"}, "state": {loc.Query().Get("state")}}
	cb := httptest.NewRequest(http.MethodPost, "/api/auth/oidc/apple/callback", strings.NewReader(form.Encode()))
	cb.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cb.Header.Set("User-Agent", userAgent)
	cb.AddCookie(&http.Cookie{Name: state.Name, Value: state.Value})
	out := httptest.NewRecorder()
	h.router.ServeHTTP(out, cb)
	return out
}

// The callback tags the account insert with where the signup came from: the iPhone app when the flow returns to the app's finish
// page, else the browser's device class; the source cookie is read at start, because Apple's callback POST carries none.
func TestCallbackTagsSignupSource(t *testing.T) {
	cases := []struct {
		name, ret, src, ua string
		want               signupsource.Info
	}{
		{"app sign-in sheet, no web source", signupsource.AppFinishPath, "", testUAiPhone, signupsource.Info{Client: "ios_app", Source: "app_store"}},
		{"app sign-in sheet after a Reddit visit", signupsource.AppFinishPath, "reddit", testUAiPhone, signupsource.Info{Client: "ios_app", Source: "reddit"}},
		{"phone browser from Google", "", "google", testUAiPhone, signupsource.Info{Client: "web_mobile", Source: "google"}},
		{"computer, no cookie", "/settings", "", testUAMac, signupsource.Info{Client: "web_desktop", Source: "unknown"}},
		{"forged cookie value", "", "https://evil.example/x", testUAMac, signupsource.Info{Client: "web_desktop", Source: "unknown"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newAppleHarness(t)
			rec := h.signInWith(c.ret, c.src, c.ua)
			if rec.Code != http.StatusFound || len(h.signups) != 1 {
				t.Fatalf("callback = %d, ensure calls %d", rec.Code, len(h.signups))
			}
			if h.signups[0] != c.want {
				t.Errorf("signup info = %+v, want %+v", h.signups[0], c.want)
			}
		})
	}
}
