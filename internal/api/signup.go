package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/apohor/rivolt/internal/applebill"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/billingdates"
	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/entitlements"
	"github.com/apohor/rivolt/internal/histwin"
	"github.com/apohor/rivolt/internal/idp"
	"github.com/apohor/rivolt/internal/metrics"
	"github.com/apohor/rivolt/internal/settings"
	"github.com/apohor/rivolt/internal/signuprequests"
	"github.com/apohor/rivolt/internal/signupsource"
)

// passwordMinLen is the minimum accepted password length.
const passwordMinLen = 12

var (
	reUpper   = regexp.MustCompile(`[A-Z]`)
	reLower   = regexp.MustCompile(`[a-z]`)
	reDigit   = regexp.MustCompile(`[0-9]`)
	reSpecial = regexp.MustCompile(`[^A-Za-z0-9]`)
)

// validatePassword enforces the client-facing complexity rules so the
// backend and frontend agree. The matching checklist is rendered live
// in the /signup page.
func validatePassword(p string) string {
	if len(p) < passwordMinLen {
		return "password must be at least 12 characters"
	}
	for _, check := range []struct {
		re  *regexp.Regexp
		msg string
	}{
		{reUpper, "password must contain at least one uppercase letter"},
		{reLower, "password must contain at least one lowercase letter"},
		{reDigit, "password must contain at least one digit"},
		{reSpecial, "password must contain at least one special character"},
	} {
		if !check.re.MatchString(p) {
			return check.msg
		}
	}
	return ""
}

// isValidEmail is a minimal sanity-check; we do not try to be RFC-
// complete. The IdP will reject anything truly malformed anyway.
func isValidEmail(s string) bool {
	at := strings.IndexByte(s, '@')
	if at < 1 || at == len(s)-1 {
		return false
	}
	for _, c := range s {
		if unicode.IsSpace(c) {
			return false
		}
	}
	return true
}

// handleSignup — POST /api/signup (public)
//
// Body:
//
//	{
//	  "signup_token":  "ABCDEFGHIJKLMNOPQRSTUV234X",
//	  "display_name":  "Alice",        // optional
//	  "password":      "S3cur3P@ssword!"
//	}
//
// Email comes from the signup_requests row the admin approved, so
// the client doesn't supply it (and can't override it). The legacy
// invite_code path was removed in v0.18.29 once the token flow
// drained any in-flight codes.
//
// Success: 201 {"ok": true, "signed_in": bool}
// Client errors: 400 / 409 / 410
// Backend errors: 502 / 500
//
// signed_in reports whether the response also planted a Rivolt
// session cookie. The user has just proven they own the approved
// email (the token came from it) and chosen a password, so making
// them sign in again straight away only adds a step - and the old
// "wait a minute, then sign in" screen is where some signups gave up.
// issueSession may be nil (no auth configured); the SPA then falls
// back to sending the user to /login.
func handleSignup(d *sql.DB, srs *signuprequests.Store, ac idp.UserProvider, issueSession func(http.ResponseWriter, *http.Request, uuid.UUID) error, m *metrics.Metrics, log *slog.Logger, capOK func(context.Context) (bool, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			SignupToken string `json:"signup_token"`
			DisplayName string `json:"display_name"`
			Password    string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid body"})
			return
		}

		body.SignupToken = strings.TrimSpace(body.SignupToken)
		body.DisplayName = strings.TrimSpace(body.DisplayName)

		if body.SignupToken == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "signup_token is required"})
			return
		}
		if srs == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "token signup disabled"})
			return
		}
		tokenReq, err := srs.LookupToken(r.Context(), body.SignupToken)
		if err != nil {
			signupTokenFailed(w, r, m, log, "post", err, "signup link is invalid or expired")
			return
		}
		countSignupToken(m, "post", "ok")
		// A link approved automatically (no admin named) is only good while
		// there is room: the cap is checked again here, because many links
		// can be out at once. An admin's approval is exempt, as always.
		if tokenReq.DecidedBy == nil && capOK != nil {
			if ok, err := capOK(r.Context()); err != nil || !ok {
				writeJSON(w, http.StatusConflict, map[string]any{"error": "Rivolt is at capacity right now. Your link stays valid for 14 days; please try again later."})
				return
			}
		}
		email := tokenReq.Email
		if body.DisplayName == "" {
			body.DisplayName = email
		}

		// --- Validate ---
		if !isValidEmail(email) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "valid email is required"})
			return
		}
		if msg := validatePassword(body.Password); msg != "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": msg})
			return
		}

		// --- Create the user row (username = email) ---
		// Tagged as a signup (internal/signupsource): the account records this browser's device class and source cookie. It is
		// counted (db.SignupObserver: signup_created, rivolt_signups_total) only once the IdP account exists, below: a refused IdP
		// create deletes this row and the person retries with the same token.
		signupCtx := db.DeferSignupReport(signupsource.With(r.Context(), signupsource.FromRequest(r)))
		userID, err := db.CreateUser(signupCtx, d, email, email, body.DisplayName, "user")
		if err != nil {
			if errors.Is(err, db.ErrUserExists) {
				writeJSON(w, http.StatusConflict, map[string]any{"error": "email already registered"})
				return
			}
			if log != nil {
				log.Error("signup: create user", "err", err.Error())
			}
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to create user"})
			return
		}

		// --- Provision into IdP ---
		if ac != nil && ac.Enabled() {
			if err := ac.CreateUser(r.Context(), idp.CreateRequest{
				Username:    email,
				Email:       email,
				DisplayName: body.DisplayName,
				Role:        "user",
				Password:    body.Password,
			}); err != nil {
				// Roll back the rivolt row so the user can retry.
				if derr := db.DeleteUser(r.Context(), d, userID); derr != nil && log != nil {
					log.Error("signup: rollback after idp create failed",
						"id", userID.String(), "err", derr.Error())
				}
				if log != nil {
					log.Error("signup: idp create", "err", err.Error())
				}
				writeJSON(w, http.StatusBadGateway, map[string]any{"error": "account provisioning failed"})
				return
			}
		}

		// --- Consume the token ---
		// Mark the signup token used after provisioning so a failed
		// IdP create leaves the token available for the user to
		// retry. A race that double-consumes is logged but not
		// rolled back — the account is already created.
		if _, err := srs.ConsumeToken(r.Context(), body.SignupToken); err != nil && log != nil {
			log.Warn("signup: consume token after successful create",
				"request_id", tokenReq.ID.String(), "user_id", userID.String(), "err", err.Error())
		}

		db.ReportSignup(signupCtx, userID)
		db.RecordServerEvent(r.Context(), d, userID, db.EventSignupComplete, map[string]any{"method": "email"})

		signedIn := false
		if issueSession != nil {
			if err := issueSession(w, r, userID); err != nil {
				if log != nil {
					log.Warn("signup: issue session", "user_id", userID.String(), "err", err.Error())
				}
			} else {
				signedIn = true
			}
		}
		writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "signed_in": signedIn})
	}
}

// meRole is the role /api/auth/me reports: "user" when unknown, and for an
// admin when the deployment hides the admin surface.
func meRole(role string, hideAdmin bool) string {
	if role == "" || (hideAdmin && role == "admin") {
		return "user"
	}
	return role
}

// meResponse is GET /api/auth/me for a signed-in user. Units is the account's resolved display units (a settings.Units) when
// the server has a settings store, else absent. A visitor with no session at all gets meSignedOut instead.
type meResponse struct {
	Authenticated       bool            `json:"authenticated"`
	UserID              string          `json:"user_id"`
	Username            string          `json:"username"`
	Role                string          `json:"role"`
	OnboardingCompleted bool            `json:"onboarding_completed"`
	Terms               termsState      `json:"terms"`
	Units               *settings.Units `json:"units,omitempty"`
	// Passkeys is true when this server offers passkeys to the signed-in user (the routes under /api/auth/passkeys exist), so
	// Settings shows the card only where it can work. Absent (false) where passkeys are off, such as prod today.
	Passkeys bool `json:"passkeys,omitempty"`
	// ProPromptsHidden lists the Pro prompts the person turned away with "Not now" and that stay hidden now (pro_prompts.go); absent when
	// none is. A failed read lists every place (fail closed). Only a free account has it.
	ProPromptsHidden []string `json:"pro_prompts_hidden,omitempty"`
	// The plan (Rivolt Pro): see PlanFields. Absent when the entitlement lookup failed, which a client treats as "unchanged behaviour,
	// no paywall".
	*PlanFields
}

// PlanFields are the Pro plan fields of GET /api/auth/me, flat in the response. plan is "free" or "pro". plan_source says what makes it
// Pro (stripe, apple, founding, grant, trial; billing_off on a server with billing off; demo for the demo account), null on free.
// plan_period_end is when that grant ends (grace included), null on free or when it has no end. plan_trial_ends is the trial's end, only
// while the trial is what grants Pro. billing_enabled false means this server sells nothing: clients hide every paywall control.
type PlanFields struct {
	Plan          string     `json:"plan"`
	PlanSource    *string    `json:"plan_source"`
	PlanPeriodEnd *time.Time `json:"plan_period_end"`
	PlanTrialEnds *time.Time `json:"plan_trial_ends"`
	// PlanCancelsAt is set while a paid subscription is set to not renew: Pro until then ("cancelled, paid until ...", Resubscribe).
	// PlanGraceEnds is set while a paid subscription's renewal has failed and the 7-day grace is running ("payment failed, update your
	// card by ..."). Both null otherwise; plan_period_end is the same instant (grace included) in either case.
	PlanCancelsAt *time.Time `json:"plan_cancels_at"`
	PlanGraceEnds *time.Time `json:"plan_grace_ends"`
	// PlanEndedAt and PlanEndedSource describe a lapse: on a free account that once had Pro, when the most recent grant stopped and which
	// source it was (stripe, apple, trial, founding, grant), for "Your Pro ended on ...". Null on an account that never had Pro.
	PlanEndedAt     *time.Time `json:"plan_ended_at"`
	PlanEndedSource *string    `json:"plan_ended_source"`
	// PlanDateBasis says how to show the plan's dates (B8; internal/billingdates): "utc_date" for a Stripe, founding, trial, grant or billing-off
	// plan, whose dates are the UTC calendar dates in the plan_*_date fields below (show them as plain dates, no zone conversion, no "UTC" suffix:
	// they match Stripe's Portal and our emails); "instant" for an Apple plan, whose dates the client formats on the device as Apple does (no
	// *_date field is set); null when the account has never had Pro. The *_date fields are the UTC calendar date of the instant of the same name
	// ("YYYY-MM-DD"), null when that instant is null or the basis is not utc_date. The instants stay as they were, for ordering and countdowns.
	PlanDateBasis     *string `json:"plan_date_basis"`
	PlanPeriodEndDate *string `json:"plan_period_end_date"`
	PlanTrialEndsDate *string `json:"plan_trial_ends_date"`
	PlanCancelsDate   *string `json:"plan_cancels_date"`
	PlanGraceEndsDate *string `json:"plan_grace_ends_date"`
	PlanEndedDate     *string `json:"plan_ended_date"`
	BillingEnabled    bool    `json:"billing_enabled"`
	// ManageSubscription is true only when billing is off but the account holds a Stripe subscription that is not over: it keeps renewing,
	// so the client shows "Manage subscription" (POST /api/billing/portal, which works with billing off) and nothing else about plans.
	// Absent otherwise.
	ManageSubscription bool `json:"manage_subscription,omitempty"`
	// PaidViaStripe is true when the account has a Stripe subscription that is live now, whatever else grants Pro. A client that sells Pro
	// in the app hides its purchase button then (a second purchase would pay twice); absent otherwise. The server still records both.
	PaidViaStripe bool `json:"paid_via_stripe,omitempty"`
	// HistoryDays is the free window's length in days on a free account (it changes through the month), null on a Pro one and where billing
	// is off; HistoryFrom is the first day (YYYY-MM-DD, UTC) it shows. History older than that is not shown (402 outside_free_window for a
	// single drive or charge, with the same two values), and is never deleted. Clients show these, never a number of their own.
	HistoryDays *int    `json:"history_days"`
	HistoryFrom *string `json:"history_from"`
	// HistoryMonths is how many calendar months before the current one the window reaches back (histwin.Months, or 12 for an account created before the
	// cutoff); null where HistoryDays is. Clients that name the window in words take the number from here and never carry it.
	HistoryMonths *int `json:"history_months"`
	// PlannerProOnly is true on a free account for which trip planning is Pro (created at or after RIVOLT_PLANNER_PRO_FROM): its plan, what-if,
	// advice, multi-day and saved-trip writes answer 402 pro_required. Absent otherwise (an older server never sends it: clients treat that as open).
	PlannerProOnly bool `json:"planner_pro_only,omitempty"`
	// PlanPhase is the account's phase under the Pro-only model (docs/PRO_ONLY_MODEL.md): trial, grace, paused, pro or free (grandfathered).
	// Absent while the model is off (RIVOLT_PRO_ONLY_FROM unset), so an older client and a server with the model off see no change. In trial,
	// plan_trial_ends null means the trial has not started: it starts when the first truck is connected.
	PlanPhase string `json:"plan_phase,omitempty"`
	// PlanTrialGraceEnds is when the grace after the trial (or the founding year) runs out; set only in the grace phase, when the account is
	// still Pro (plan_source names the trial or founding row that ended).
	PlanTrialGraceEnds *time.Time `json:"plan_trial_grace_ends,omitempty"`
	// RecordingPaused is true in the paused phase: the account's truck is not recorded until it subscribes. Absent otherwise.
	RecordingPaused bool `json:"recording_paused,omitempty"`
}

// planFor builds the plan fields for an account; nil when the lookup failed.
func planFor(ctx context.Context, e *entitlements.Service, uid uuid.UUID) *PlanFields {
	st, err := e.State(ctx, uid)
	if err != nil {
		return nil
	}
	var created time.Time
	if !st.Pro {
		created = e.Created(ctx, uid) // only a free account has a window, and the window's length depends on the account's age
	}
	pf := planFromState(st, e.Billing(), created, time.Now())
	pf.ManageSubscription = e.ManageSubscription(ctx, uid)
	pf.PaidViaStripe = e.LivePaid(ctx, uid, entitlements.SourceStripe)
	pf.PlannerProOnly = !st.Pro && !e.PlannerOpen(ctx, uid)
	return pf
}

// planFromState is the plan fields for a computed state of the account created at created (it decides the free window's length against the
// cutoff; zero: unknown) at now.
func planFromState(st entitlements.State, billing bool, created, now time.Time) *PlanFields {
	pf := &PlanFields{Plan: "free", BillingEnabled: billing, PlanPeriodEnd: st.PeriodEnd, PlanTrialEnds: st.TrialEnds, PlanCancelsAt: st.CancelsAt, PlanGraceEnds: st.GraceEnds, PlanEndedAt: st.EndedAt}
	pf.PlanPhase, pf.PlanTrialGraceEnds, pf.RecordingPaused = st.Phase, st.TrialGraceEnds, st.Phase == entitlements.PhasePaused
	if !st.Pro {
		win := histwin.Free(now, created)
		from := win.Since.Format("2006-01-02")
		pf.HistoryDays, pf.HistoryFrom, pf.HistoryMonths = &win.Days, &from, &win.Months
	}
	if st.EndedSource != "" {
		src := st.EndedSource
		pf.PlanEndedSource = &src
	}
	if st.Pro {
		pf.Plan = "pro"
		src := st.Source
		pf.PlanSource = &src
	}
	// B8: which calendar date each instant is shown as. The basis follows the source that defines the dates: the plan's own while Pro, the lapsed
	// one on a free account that once had Pro.
	basisSource := st.EndedSource
	if st.Pro {
		basisSource = st.Source
	}
	if basis := billingdates.BasisFor(basisSource); basis != "" {
		pf.PlanDateBasis = &basis
		if basis == billingdates.UTCDate {
			pf.PlanPeriodEndDate, pf.PlanTrialEndsDate = billingdates.Date(st.PeriodEnd), billingdates.Date(st.TrialEnds)
			pf.PlanCancelsDate, pf.PlanGraceEndsDate, pf.PlanEndedDate = billingdates.Date(st.CancelsAt), billingdates.Date(st.GraceEnds), billingdates.Date(st.EndedAt)
		}
	}
	return pf
}

// meSignedOut is the answer for a visitor with no session credential at all.
type meSignedOut struct {
	Authenticated bool `json:"authenticated"`
}

// handleMeEnrichedPlan replaces auth.Service.Me with a version that also includes onboarding_completed from the DB. The auth
// logic (session resolution, role lookup) is unchanged; we read the DB row ourselves for the extra column rather than changing
// the auth package interface. It is also enriched with `units` (the account's resolved display units, when unitsFor is set),
// `passkeys`, and the plan fields, from e (nil: none). hideAdmin (RIVOLT_ADMIN_DISABLED) reports an admin's role as "user": the
// public site has no admin surface, so the SPA mustn't link to one. The iPhone app (a bearer token) is told
// billing_enabled false unless iosBilling (RIVOLT_BILLING_IOS) is on: its purchase UI stays hidden while the web sells, and the
// plan and history fields still say what the account has, so the limits are unchanged. With iosMinBuild above 0 (RIVOLT_APPLE_IAP_MIN_BUILD) the switch
// holds only for builds from that one up; a build without the header, or older, is told billing_enabled false. The app reads the field it already reads.
func handleMeEnrichedPlan(svc *auth.Service, d *sql.DB, hideAdmin bool, unitsFor func(ctx context.Context, uid uuid.UUID) *settings.Units, passkeys bool, e *entitlements.Service, iosBilling bool, iosMinBuild int, review *applebill.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		uid, ok := auth.UserFromContext(r.Context())
		if !ok {
			// A visitor with no session at all is not an error: the
			// landing page and the login page probe this endpoint
			// signed out, and a 401 there is console noise. Answer 200
			// {"authenticated": false}. A request that DID present a
			// session credential which didn't resolve (expired or
			// invalid) keeps the 401, so "your session expired" logic,
			// the Kratos-session-without-account signal and the
			// landing gate still see it.
			if !svc.HasCredentials(r) {
				// Never cacheable: unlike the old 401 this is a 200, and
				// a CDN or browser cache rule must not pin "signed out"
				// for a visitor who signs in a moment later.
				w.Header().Set("Cache-Control", "no-store")
				writeJSON(w, http.StatusOK, meSignedOut{})
				return
			}
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		// Reuse the exported Me logic to build the base response, but since
		// Me writes directly to w we can't intercept it. Inline the same
		// three lookups (username, role, onboarding_completed) here.
		var username string
		if d != nil {
			if un, err := db.LookupUsername(r.Context(), d, uid); err == nil {
				username = un
			}
		}
		role, _ := db.RoleFor(r.Context(), d, uid)
		role = meRole(role, hideAdmin)
		onboardingDone, _ := db.OnboardingCompleted(r.Context(), d, uid)
		w.Header().Set("Content-Type", "application/json")
		me := meResponse{
			Authenticated:       true,
			UserID:              uid.String(),
			Username:            username,
			Role:                role,
			OnboardingCompleted: onboardingDone,
			Terms:               termsView(r.Context(), d, uid),
			Passkeys:            passkeys,
		}
		if unitsFor != nil {
			me.Units = unitsFor(r.Context(), uid)
		}
		if e != nil {
			me.PlanFields = planFor(r.Context(), e, uid)
			if me.PlanFields != nil && !(iosBilling && (iosMinBuild <= 0 || appBuildAtLeast(r, iosMinBuild))) && auth.ViaBearer(r.Context()) && !sandboxReviewer(uid, r, review) {
				me.PlanFields.BillingEnabled = false
				me.PlanFields.ManageSubscription = false
			}
			if me.PlanFields != nil && me.PlanFields.Plan == "free" && d != nil {
				var changed time.Time
				if me.PlanFields.PlanEndedAt != nil {
					changed = *me.PlanFields.PlanEndedAt
				}
				me.ProPromptsHidden = hiddenPrompts(r.Context(), d, uid, changed, time.Now())
			}
		}
		_ = json.NewEncoder(w).Encode(me)
	}
}

// handleOnboardingComplete — POST /api/onboarding/complete
//
// Marks the current user's onboarding as finished. The frontend calls
// this when the user leaves the connect step, either connected or via
// "I'll connect later" - the funnel records which.
func handleOnboardingComplete(d *sql.DB, m *metrics.Metrics) func(uuid.UUID, http.ResponseWriter, *http.Request) {
	return func(uid uuid.UUID, w http.ResponseWriter, r *http.Request) {
		if err := db.SetOnboardingCompleted(r.Context(), d, uid); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		var vehicles int
		if err := d.QueryRowContext(r.Context(),
			`SELECT COUNT(*) FROM vehicles WHERE user_id = $1`, uid,
		).Scan(&vehicles); err == nil && vehicles == 0 {
			recordFunnel(r.Context(), m, uid, funnelOnboardingSkipped)
		}
		recordFunnel(r.Context(), m, uid, funnelOnboardingComplete, "vehicles", vehicles)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// signupSessionIssuer adapts the auth service for handleSignup,
// returning nil when auth isn't configured so the handler skips the
// sign-in rather than calling a nil service.
func signupSessionIssuer(a *auth.Service) func(http.ResponseWriter, *http.Request, uuid.UUID) error {
	if a == nil {
		return nil
	}
	return a.IssueSession
}

// sandboxReviewer: the account is on the operator's App Review allowlist and the app is a build with the purchase UI (older builds, 1.4.3, would show a paywall they cannot fill), so its app sees the purchase UI while the global switch
// (RIVOLT_BILLING_IOS) is still off. A lookup that fails is "no": the paywall stays hidden.
func sandboxReviewer(uid uuid.UUID, r *http.Request, c *applebill.Config) bool {
	return c != nil && c.AcceptSandbox && appBuildAtLeast(r, c.SandboxMinBuild) && c.SandboxAllowed(uid)
}
