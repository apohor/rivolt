package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/entitlements"
	"github.com/apohor/rivolt/internal/rivian"
)

// Every route of the real router has a decision for a paused account: its first segment is in the gated list or the open list. A new data
// route under a new segment fails here until someone decides what a paused account sees.
func TestPausedGateDecidesEveryRoute(t *testing.T) {
	var undecided []string
	// The fully mounted router: first-screen and the operator's debug probes are mounted only where configured on.
	err := chi.Walk(contractRouterWith(t, true, func(d *Deps) { d.FirstScreen = &fakeFirstScreen{}; d.AdminDebugProbes = true }), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !strings.HasPrefix(route, "/api/") {
			return nil
		}
		seg := strings.TrimPrefix(route, "/api/")
		if i := strings.IndexByte(seg, '/'); i >= 0 {
			seg = seg[:i]
		}
		if !pausedGatedSegments[seg] && !pausedOpenSegments[seg] {
			undecided = append(undecided, method+" "+route)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(undecided) > 0 {
		t.Fatalf("routes with no decision for a paused account (add the first segment to pausedGatedSegments or pausedOpenSegments): %v", undecided)
	}
	for seg := range pausedGatedSegments {
		if pausedOpenSegments[seg] {
			t.Errorf("%q is in both lists", seg)
		}
	}
}

func TestPausedGated(t *testing.T) {
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"GET", "/api/drives", true}, {"GET", "/api/charges/abc", true}, {"GET", "/api/state", true}, {"GET", "/api/vehicles", true},
		{"POST", "/api/trips/plan", true}, {"GET", "/api/ledger", true},
		{"GET", "/api/trips/shares", false}, {"GET", "/api/trips/saved/abc/shares", true}, {"GET", "/api/trips/saved/abc", true}, {"DELETE", "/api/trips/shares/abc", false}, {"GET", "/api/battery-temp/v1", true},
		{"DELETE", "/api/charges/abc", false}, {"DELETE", "/api/drives/x", false},
		{"GET", "/api/export", false}, {"GET", "/api/data/backup", false}, {"DELETE", "/api/data/account", false},
		{"GET", "/api/auth/me", false}, {"GET", "/api/settings/units", false}, {"POST", "/api/billing/checkout", false},
		{"GET", "/api/weekly-recap/unsubscribe", false}, {"POST", "/api/statement-email/unsubscribe", false}, {"GET", "/api/first-screen", true},
		{"POST", "/api/drives/x/efficiency", true}, {"GET", "/api/demo", false}, {"POST", "/api/auth/logout", false}, {"GET", "/api/maps/tiles/x", false},
	} {
		if got := pausedGated(c.method, c.path); got != c.want {
			t.Errorf("%s %s = %v, want %v", c.method, c.path, got, c.want)
		}
	}
}

func TestPausedReadGateAndConnectGate(t *testing.T) {
	paused, trial, other := uuid.New(), uuid.New(), uuid.New()
	phase := func(_ context.Context, uid uuid.UUID) string {
		switch uid {
		case paused:
			return entitlements.PhasePaused
		case trial:
			return entitlements.PhaseTrial
		}
		return ""
	}
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	read, conn := pausedReadGateMW(phase)(ok), connectGateMW(phase)(ok)
	do := func(h http.Handler, uid uuid.UUID, method, path string) (int, string) {
		req := httptest.NewRequest(method, path, nil)
		req = req.WithContext(auth.WithUser(req.Context(), uid))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	if code, body := do(read, paused, "GET", "/api/drives"); code != 402 || !strings.Contains(body, `"reason":"paused"`) {
		t.Fatalf("paused read = %d %s", code, body)
	}
	for _, c := range []struct {
		uid          uuid.UUID
		method, path string
		want         int
	}{
		{paused, "GET", "/api/export", 200}, {paused, "DELETE", "/api/charges/x", 200}, {paused, "GET", "/api/auth/me", 200},
		{trial, "GET", "/api/drives", 200}, {other, "GET", "/api/drives", 200},
	} {
		if code, _ := do(read, c.uid, c.method, c.path); code != c.want {
			t.Errorf("%s %s = %d, want %d", c.method, c.path, code, c.want)
		}
	}
	if code, body := do(conn, paused, "POST", "/api/settings/rivian/login"); code != 402 || !strings.Contains(body, `"reason":"connect"`) {
		t.Fatalf("paused connect = %d %s", code, body)
	}
	for _, uid := range []uuid.UUID{trial, other} {
		if code, _ := do(conn, uid, "POST", "/api/settings/rivian/login"); code != 200 {
			t.Errorf("connect for %v = %d", uid, code)
		}
	}
	if h := pausedReadGateMW(nil)(ok); h == nil {
		t.Fatal("nil phase must pass through")
	}
}

// A refused call of a paused account is the paywall status with the paused reason, not a 502.
func TestUpstreamPausedIsPaymentRequired(t *testing.T) {
	status, body := upstreamErrorBody(rivian.ErrRecordingPaused)
	if status != http.StatusPaymentRequired || body["error"] != "pro_required" || body["reason"] != "paused" {
		t.Fatalf("%d %v", status, body)
	}
}

// Through the real router, with every optional route mounted: a paused account gets 402 reason paused on every non-DELETE route of a gated
// segment, and a request the gate did not stop fails the test. This is what catches a group of routes mounted without the
// gate (the AI routes were one).
func TestPausedGateIsAttachedToEveryGatedRoute(t *testing.T) {
	var cookie *http.Cookie
	router := contractRouterWith(t, true, func(d *Deps) {
		d.PausedPhase = func(context.Context, uuid.UUID) string { return entitlements.PhasePaused }
		d.TermsLookup = func(context.Context, uuid.UUID) (db.Terms, error) { return db.Terms{}, nil }
		d.FirstScreen = &fakeFirstScreen{}
		d.AdminDebugProbes = true
		rec := httptest.NewRecorder()
		if err := d.Auth.IssueSession(rec, httptest.NewRequest(http.MethodGet, "/", nil), uuid.New()); err != nil {
			t.Fatal(err)
		}
		cookie = rec.Result().Cookies()[0]
	})
	type rt struct{ method, route string }
	var routes []rt
	_ = chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if strings.HasPrefix(route, "/api/") {
			routes = append(routes, rt{method, route})
		}
		return nil
	})
	var open []string
	checked := 0
	for _, x := range routes {
		path := strings.NewReplacer("{id}", "x", "*", "x").Replace(x.route)
		path = regexp.MustCompile(`\{[^}]*\}`).ReplaceAllString(path, "x")
		if !pausedGated(x.method, path) {
			continue
		}
		checked++
		req := httptest.NewRequest(x.method, path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		router.(http.Handler).ServeHTTP(rec, req)
		if rec.Code != http.StatusPaymentRequired || !strings.Contains(rec.Body.String(), `"reason":"paused"`) {
			open = append(open, fmt.Sprintf("%s %s -> %d", x.method, x.route, rec.Code))
		}
	}
	if checked < 30 {
		t.Fatalf("only %d gated routes checked; the walk is broken", checked)
	}
	// Listing the links of a saved trip stays open: people must always be able to see and turn off public links to their data.
	req := httptest.NewRequest(http.MethodGet, "/api/trips/shares", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	router.(http.Handler).ServeHTTP(rec, req)
	// Not 402 and not an unmounted route: the handler ran (500 here, on the test's unreachable database).
	if rec.Code == http.StatusPaymentRequired || rec.Code == http.StatusNotFound || rec.Code == http.StatusMethodNotAllowed {
		t.Errorf("a paused account's list of its share links answers %d", rec.Code)
	}
	if len(open) > 0 {
		t.Fatalf("gated routes a paused account can reach:\n%s", strings.Join(open, "\n"))
	}
}

// An operator viewing an account as that account is not gated: support has to see what the account sees.
func TestPausedReadGateSkipsImpersonation(t *testing.T) {
	uid := uuid.New()
	h := pausedReadGateMW(func(context.Context, uuid.UUID) string { return entitlements.PhasePaused })(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	req := httptest.NewRequest("GET", "/api/drives", nil)
	ctx := auth.WithImpersonation(req.Context(), uuid.New(), uid)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(ctx))
	if rec.Code != 200 {
		t.Fatalf("impersonating operator got %d", rec.Code)
	}
}
