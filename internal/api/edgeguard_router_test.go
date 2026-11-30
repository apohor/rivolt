package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/edgeguard"
)

func edgeRouter(t *testing.T, held bool) http.Handler {
	t.Helper()
	svc, err := auth.New(auth.Config{UserIDFor: db.UserIDFor})
	if err != nil {
		t.Fatal(err)
	}
	return New(Deps{
		Auth: svc,
		EdgeGuard: &edgeguard.Config{
			Site:         "cloud",
			VerifyOrigin: func(_ context.Context, jwt string) bool { return jwt == "valid-fake-jwt" },
		},
		LeaseHeld: func() bool { return held },
	})
}

// The middleware is mounted in the real chain (api.New): a write while the lease is not held is refused before any handler.
func TestEdgeGuardRouter_RefusesWritesBeforeAnyHandlerAndStampsTheSite(t *testing.T) {
	r := edgeRouter(t, false)
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(m, "/api/auth/logout", nil))
		if rec.Code != 503 || rec.Header().Get("X-Rivolt-Not-Executed") != "lease" || rec.Header().Get("X-Rivolt-Site") != "cloud" {
			t.Errorf("%s: %d not-executed=%q site=%q", m, rec.Code, rec.Header().Get("X-Rivolt-Not-Executed"), rec.Header().Get("X-Rivolt-Site"))
		}
	}
	// A read still goes through and is stamped; a client-sent signal is dropped.
	req := httptest.NewRequest("GET", "/api/charging-networks", nil)
	req.Header.Set("X-Rivolt-Not-Executed", "lease")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Header().Get("X-Rivolt-Site") != "cloud" || rec.Header().Get("X-Rivolt-Not-Executed") != "" {
		t.Errorf("GET: site=%q not-executed=%q", rec.Header().Get("X-Rivolt-Site"), rec.Header().Get("X-Rivolt-Not-Executed"))
	}
	// Held: a write is not refused by the middleware.
	rec = httptest.NewRecorder()
	edgeRouter(t, true).ServeHTTP(rec, httptest.NewRequest("POST", "/api/auth/logout", nil))
	if rec.Header().Get("X-Rivolt-Not-Executed") != "" {
		t.Error("a held site refused a write")
	}
}

// The visitor address reaches the per-IP limiter only with a valid Access JWT (the public-read limiter allows 60 a minute per address).
func TestEdgeGuardRouter_VisitorAddressNeedsAValidAccessJWT(t *testing.T) {
	hit := func(r http.Handler, visitor, jwt string) int {
		req := httptest.NewRequest("GET", "/api/charging-networks", nil)
		req.RemoteAddr = "192.0.2.50:4000"
		if visitor != "" {
			req.Header.Set("X-Rivolt-Visitor-Ip", visitor)
		}
		if jwt != "" {
			req.Header.Set("Cf-Access-Jwt-Assertion", jwt)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec.Code
	}
	// Without a JWT the header is ignored: every request is the peer's, so one visitor's flood limits the peer, and a different claimed
	// address does not get a fresh bucket.
	r := edgeRouter(t, true)
	for i := 0; i < 60; i++ {
		hit(r, "198.51.100.1", "")
	}
	if got := hit(r, "198.51.100.2", ""); got != 429 {
		t.Fatalf("no JWT: a claimed address got its own bucket (status %d)", got)
	}
	// With the valid JWT the claimed address is the key: A is exhausted, B is not, and the peer is untouched.
	r = edgeRouter(t, true)
	for i := 0; i < 60; i++ {
		hit(r, "198.51.100.1", "valid-fake-jwt")
	}
	if got := hit(r, "198.51.100.1", "valid-fake-jwt"); got != 429 {
		t.Fatalf("valid JWT: visitor A not limited on its own address (status %d)", got)
	}
	if got := hit(r, "198.51.100.2", "valid-fake-jwt"); got == 429 {
		t.Fatal("valid JWT: visitor B shares A's bucket")
	}
	if got := hit(r, "", ""); got == 429 {
		t.Fatal("the peer's bucket was spent by the visitors' requests")
	}
	// A forged JWT is the same as none.
	if got := hit(r, "198.51.100.3", "forged"); got == 429 {
		t.Fatal("unexpected limit on the peer bucket after only one request")
	}
}
