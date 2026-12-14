package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/entitlements"
	"github.com/apohor/rivolt/internal/rivian"
)

// Every route of the real router has a decision for a paused account: its first segment is in the gated list or the open list. A new data
// route under a new segment fails here until someone decides what a paused account sees.
func TestPausedGateDecidesEveryRoute(t *testing.T) {
	var undecided []string
	err := chi.Walk(contractRouter(t), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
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
		{"DELETE", "/api/charges/abc", false}, {"DELETE", "/api/drives/x", false},
		{"GET", "/api/export", false}, {"GET", "/api/data/backup", false}, {"DELETE", "/api/data/account", false},
		{"GET", "/api/auth/me", false}, {"GET", "/api/settings/units", false}, {"POST", "/api/billing/checkout", false},
		{"GET", "/api/demo", false}, {"POST", "/api/auth/logout", false}, {"GET", "/api/maps/tiles/x", false},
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
