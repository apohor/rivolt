package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/entitlements"
)

// The Pro-only model's paused read gate (docs/PRO_ONLY_MODEL.md section 3). A paused account (trial and grace over, nothing paid) sees the
// demo views and the paywall, not its own data: its own-data routes answer 402 {"error":"pro_required","reason":"paused"}. Nothing is deleted
// and nothing here touches Rivian. Export, deletion, settings, the plan, support and sign-out stay open in every phase (Terms: export and
// deletion are free, always), and so does every DELETE (removing one's own rows is deletion).
//
// The decision is by the first path segment under /api, listed once below. TestPausedGateDecidesEveryRoute walks the real router and fails
// when a route's segment is in neither list, so a new data route cannot be added without deciding what a paused account sees.

// pausedGatedSegments are the own-data routes (first segment under /api).
var pausedGatedSegments = map[string]bool{
	"activity": true, "charge-split": true, "charges": true, "chart-points": true, "drives": true, "insights": true, "ledger": true,
	"live-destination": true, "live-drive": true, "live-session": true, "milestones": true, "r2-arrival": true, "samples": true,
	"first-screen": true, "sleep-activity": true, "state": true, "statement-email": true, "trips": true, "vehicles": true, "weekly-recap": true,
	"year-in-rivolt": true,
	// The operator's debug probes (RIVOLT_ADMIN_DEBUG_PROBES, preview and local only): they call Rivian, which a paused account does not.
	"battery-temp": true, "parallax-raw": true, "supported-features": true, "charging-schema": true, "charging-field": true, "charging-frames": true,
}

// pausedOpenSegments are the routes a paused account keeps: sign-in and account, the plan and billing, settings, export and deletion, the
// Terms, support and notices, reference data (maps, geocoding, charging networks), the demo, and the operator and probe routes.
var pausedOpenSegments = map[string]bool{
	"admin": true, "app": true, "auth": true, "billing": true, "changelog": true, "charging-networks": true, "config": true, "data": true,
	"demo": true, "events": true, "export": true, "geocode": true, "health": true, "import": true, "imports": true, "maps": true,
	"notices": true, "onboarding": true, "onboarding-email": true, "pro": true, "public": true, "push": true, "ready": true,
	"rivian-expiry-email": true, "settings": true, "signup": true, "terms": true,
}

// pausedGated says whether a paused account's request is answered 402: an own-data route, except a DELETE. A segment in neither list is
// left open here (fail open); the route test is what keeps that from happening.
func pausedGated(method, path string) bool {
	// A DELETE is deletion; an unsubscribe link carries its own signed token and must work for everyone.
	if method == http.MethodDelete || strings.HasSuffix(path, "/unsubscribe") {
		return false
	}
	// People must always be able to see and turn off the public links to their own data: list the links of a saved trip (revoking is a DELETE).
	if method == http.MethodGet && strings.HasPrefix(path, "/api/trips/saved/") && strings.HasSuffix(path, "/shares") {
		return false
	}
	seg := strings.TrimPrefix(path, "/api/")
	if i := strings.IndexByte(seg, '/'); i >= 0 {
		seg = seg[:i]
	}
	return pausedGatedSegments[seg]
}

// pausedReasonBody is the 402 body for a paused or connect refusal.
type pausedReasonBody struct {
	Error  string `json:"error"`
	Reason string `json:"reason"`
}

func writeProRequiredReason(w http.ResponseWriter, reason string) {
	writeJSON(w, http.StatusPaymentRequired, pausedReasonBody{Error: "pro_required", Reason: reason})
}

// phaseOf is the account's Pro-only phase ("" while the model is off or the lookup fails: fail open).
type phaseOf func(ctx context.Context, uid uuid.UUID) string

func phaseFromEntitlements(e *entitlements.Service) phaseOf {
	if e == nil {
		return nil
	}
	return func(ctx context.Context, uid uuid.UUID) string {
		st, err := e.State(ctx, uid)
		if err != nil {
			return ""
		}
		return st.Phase
	}
}

// pausedReadGateMW answers 402 (reason "paused") to a paused account's own-data requests. The demo user and an operator impersonating are
// never paused. Nil phase: no gate.
func pausedReadGateMW(phase phaseOf) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if phase == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			uid, ok := auth.UserFromContext(r.Context())
			if !ok || isDemoUser(uid) || auth.IsImpersonating(r.Context()) || !pausedGated(r.Method, r.URL.Path) || phase(r.Context(), uid) != entitlements.PhasePaused {
				next.ServeHTTP(w, r)
				return
			}
			writeProRequiredReason(w, "paused")
		})
	}
}

// connectGateMW answers 402 (reason "connect") to a paused account that tries to connect a Rivian account or read its vehicles from Rivian.
// A trial or grace account can connect; the stored session of a paused one is kept.
func connectGateMW(phase phaseOf) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if phase == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if uid, ok := auth.UserFromContext(r.Context()); ok && !isDemoUser(uid) && phase(r.Context(), uid) == entitlements.PhasePaused {
				writeProRequiredReason(w, "connect")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// phaseOf is the paused gates' phase lookup for these Deps: the test hook when set, else the entitlements service (nil: no gate).
func (d Deps) phaseOf() phaseOf {
	if d.PausedPhase != nil {
		return d.PausedPhase
	}
	return phaseFromEntitlements(d.Entitlements)
}
