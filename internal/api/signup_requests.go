package api

// HTTP handlers for the pre-account signup request flow. Public
// POST /api/signup/request lets anyone ask for access; admin
// GET / approve / reject endpoints live under /api/admin and are
// gated by the existing requireAdminMW.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/email"
	"github.com/apohor/rivolt/internal/emailshell"
	"github.com/apohor/rivolt/internal/logging"
	"github.com/apohor/rivolt/internal/metrics"
	"github.com/apohor/rivolt/internal/signuprequests"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// signupRequestRow is the JSON shape returned to the admin SPA.
// Mirrors signuprequests.Request with stringified ids/times so the
// frontend can render directly.
type signupRequestRow struct {
	ID             string  `json:"id"`
	Email          string  `json:"email"`
	Message        string  `json:"message"`
	Status         string  `json:"status"`
	SignupToken    *string `json:"signup_token,omitempty"`
	TokenExpiresAt *string `json:"token_expires_at,omitempty"`
	TokenUsedAt    *string `json:"token_used_at,omitempty"`
	DecidedBy      *string `json:"decided_by,omitempty"`
	DecidedAt      *string `json:"decided_at,omitempty"`
	RequestedAt    string  `json:"requested_at"`
}

func toSignupRequestRow(r signuprequests.Request) signupRequestRow {
	row := signupRequestRow{
		ID:          r.ID.String(),
		Email:       r.Email,
		Message:     r.Message,
		Status:      r.Status,
		RequestedAt: r.RequestedAt.UTC().Format(time.RFC3339),
	}
	// The token itself never goes to the admin list (the row holds only its hash,
	// and the one-time link is in the approval response): a marker says one was
	// issued, which is all the list shows.
	if r.SignupToken != nil {
		issued := "issued"
		row.SignupToken = &issued
	}
	if r.TokenExpiresAt != nil {
		s := r.TokenExpiresAt.UTC().Format(time.RFC3339)
		row.TokenExpiresAt = &s
	}
	if r.TokenUsedAt != nil {
		s := r.TokenUsedAt.UTC().Format(time.RFC3339)
		row.TokenUsedAt = &s
	}
	if r.DecidedBy != nil {
		s := r.DecidedBy.String()
		row.DecidedBy = &s
	}
	if r.DecidedAt != nil {
		s := r.DecidedAt.UTC().Format(time.RFC3339)
		row.DecidedAt = &s
	}
	return row
}

// signupReviewURL is where the new-signup email sends an admin: the waiting list on the admin site. RIVOLT_ADMIN_URL
// when the admin site runs apart; else this install's own /admin, unless the admin is split off it (then no link:
// the public site's /admin answers 404).
func signupReviewURL(baseURL, adminURL string, adminDisabled bool) string {
	// RIVOLT_ADMIN_URL is the admin site's origin; one written with /admin on the end must not give /admin/admin.
	if a := strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(adminURL), "/"), "/admin"); a != "" {
		return a + "/admin/signups"
	}
	if b := strings.TrimRight(strings.TrimSpace(baseURL), "/"); b != "" && !adminDisabled {
		return b + "/admin/signups"
	}
	return ""
}

// handleSignupRequestCreate — POST /api/signup/request (public)
//
// Body: {"email": "...", "message": "..."}
// 201 on success. Returns a generic 200 even on already-pending so
// requesters can't enumerate prior submissions.
func handleSignupRequestCreate(store *signuprequests.Store, mailer *email.Client, logger *slog.Logger, auto *autoApprove, reviewURL string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "signup requests disabled"})
			return
		}
		var body struct {
			Email   string `json:"email"`
			Message string `json:"message"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid body"})
			return
		}
		reqEmail := strings.ToLower(strings.TrimSpace(body.Email))
		if !isValidEmail(reqEmail) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid email"})
			return
		}
		// Cap stored message so a hostile caller can't fill the table.
		message := strings.TrimSpace(body.Message)
		if len(message) > 2000 {
			message = message[:2000]
		}
		// Under the signup cap, an email request is approved at once: the
		// signup link goes to the address, and clicking it is what verifies
		// the email (the account only exists after that). Over the cap, or
		// with auto-approval off, the request waits for an admin as before.
		if auto != nil {
			if handled := auto.try(w, r, store, logger, reqEmail, message); handled {
				return
			}
		}
		_, err := store.Create(r.Context(), reqEmail, message)
		switch {
		case err == nil:
			// Fire-and-forget admin notification. Don't block the
			// requester on mailer latency.
			go notifyAdmin(context.Background(), mailer, logger,
				"New Rivolt signup request: "+reqEmail,
				"A new sign-up request landed:\n\n"+
					"  Email:   "+reqEmail+"\n"+
					(func() string {
						if message == "" {
							return ""
						}
						return "  Message: " + message + "\n"
					})()+
					(func() string {
						if reviewURL == "" {
							return ""
						}
						return "\nReview at " + reviewURL + "\n"
					})(),
			)
			writeJSON(w, http.StatusCreated, map[string]any{"ok": true})
		case errors.Is(err, signuprequests.ErrAlreadyPending):
			// Same shape as success — the requester sees a friendly
			// "we'll be in touch" on either path.
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "already_pending": true})
		default:
			if logger != nil {
				logger.WarnContext(r.Context(), "signup request create failed",
					slog.String("email_hash", logging.IDHash(reqEmail)),
					slog.String("err", logging.ScrubErr(err)),
				)
			}
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal error"})
		}
	}
}

// handleAdminSignupRequestsList — GET /api/admin/signup-requests?status=pending
func handleAdminSignupRequestsList(store *signuprequests.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "signup requests disabled"})
			return
		}
		status := r.URL.Query().Get("status")
		list, err := store.List(r.Context(), status)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		out := make([]signupRequestRow, 0, len(list))
		for _, row := range list {
			out = append(out, toSignupRequestRow(row))
		}
		writeJSON(w, http.StatusOK, map[string]any{"requests": out})
	}
}

// handleAdminSignupRequestApprove — POST /api/admin/signup-requests/{id}/approve
//
// Mints a single-use signup token + expiry on the row, stamps the
// admin as decided_by, and emails the requester a magic link
//
//	https://rivolt.dev/signup?token=<token>
//
// Email is best-effort: the response carries the token + link
// regardless so the admin can copy/paste a manual forward when
// the mailer has a hiccup. We no longer mint invite_codes on approval;
// the legacy code-redeem path stays only for codes already
// distributed before this flow shipped.
func handleAdminSignupRequestApprove(d *sql.DB, store *signuprequests.Store, mailer *email.Client, baseURL string, logger *slog.Logger, m *metrics.Metrics) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		adminID, ok := auth.UserFromContext(r.Context())
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		id, err := uuid.Parse(chi.URLParam(r, "id"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid id"})
			return
		}
		if store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "approval flow disabled"})
			return
		}
		row, err := store.ApproveWithToken(r.Context(), id, adminID, 0)
		if err != nil {
			if errors.Is(err, signuprequests.ErrNotPending) {
				writeJSON(w, http.StatusConflict, map[string]any{"error": "request not pending"})
				return
			}
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		token := ""
		if row.SignupToken != nil {
			token = *row.SignupToken
		}
		link := signupLink(baseURL, token)
		// Best-effort email; never blocks the approval response.
		emailErr := sendApprovalEmail(r.Context(), mailer, row.Email, link)
		countSignupMail(m, "admin", emailErr)
		if emailErr != nil && logger != nil {
			logger.WarnContext(r.Context(), "signup approval email failed",
				slog.String("email_hash", logging.IDHash(row.Email)),
				slog.String("err", logging.ScrubErr(emailErr)),
			)
		}
		out := toSignupRequestRow(row)
		writeJSON(w, http.StatusOK, map[string]any{
			"request":    out,
			"link":       link,
			"email_sent": emailErr == nil,
		})
		_ = d // reserved for future per-tx work
	}
}

// signupLink composes the magic-link URL the requester clicks to
// finish signup. baseURL is the install's public origin (e.g.
// https://rivolt.dev); when empty we fall back to a relative path so
// at least copy-paste-into-the-same-tab works.
func signupLink(baseURL, token string) string {
	if token == "" {
		return ""
	}
	base := strings.TrimRight(baseURL, "/")
	if base == "" {
		return "/signup?token=" + token
	}
	return base + "/signup?token=" + token
}

// handleSignupTokenLookup — GET /api/signup/token/{token} (public)
//
// Returns {email, expires_at} when the token is valid. 410 Gone when
// it is missing / used / expired so the SPA can branch to a friendly
// "this link is no longer valid, please request a new invite" view
// without leaking which condition failed.
func handleSignupTokenLookup(store *signuprequests.Store, m *metrics.Metrics, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "signup tokens disabled"})
			return
		}
		token := chi.URLParam(r, "token")
		req, err := store.LookupToken(r.Context(), token)
		if err != nil {
			signupTokenFailed(w, r, m, logger, "get", err, "token invalid or expired")
			return
		}
		countSignupToken(m, "get", "ok")
		out := map[string]any{
			"email": req.Email,
		}
		if req.TokenExpiresAt != nil {
			out["expires_at"] = req.TokenExpiresAt.UTC().Format(time.RFC3339)
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// signupTokenResult names why a lookup failed, from a fixed set.
func signupTokenResult(err error) string {
	switch {
	case errors.Is(err, signuprequests.ErrTokenNotFound):
		return "not_found"
	case errors.Is(err, signuprequests.ErrTokenNotApproved):
		return "not_approved"
	case errors.Is(err, signuprequests.ErrTokenUsed):
		return "used"
	case errors.Is(err, signuprequests.ErrTokenExpired):
		return "expired"
	case errors.Is(err, signuprequests.ErrTokenInvalid):
		return "not_found"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "error"
}

func countSignupToken(m *metrics.Metrics, step, result string) {
	if m != nil {
		m.SignupTokenLookupsTotal.WithLabelValues(step, result).Inc()
	}
}

// signupTokenFailed counts a failed link lookup (step get or post) and answers
// it. A bad link is 410 with msg, whatever the reason. A real failure (the
// database) is 500 and one log line with no token and no email, so it is not
// mistaken for a bad link; a client that hung up is counted, not logged.
func signupTokenFailed(w http.ResponseWriter, r *http.Request, m *metrics.Metrics, logger *slog.Logger, step string, err error, msg string) {
	result := signupTokenResult(err)
	countSignupToken(m, step, result)
	switch result {
	case "error":
		if logger != nil {
			logger.ErrorContext(r.Context(), "signup token lookup failed", slog.String("step", step), slog.String("err", logging.ScrubErr(err)))
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "lookup failed"})
	case "canceled":
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "lookup canceled"})
	default:
		writeJSON(w, http.StatusGone, map[string]any{"error": msg})
	}
}

// countSignupMail counts an approval mail by path (admin, auto) and result.
func countSignupMail(m *metrics.Metrics, path string, err error) {
	if m == nil {
		return
	}
	res := "sent"
	if err != nil {
		res = "failed"
	}
	m.SignupMailTotal.WithLabelValues(path, res).Inc()
}

// handleAdminSignupRequestReject — POST /api/admin/signup-requests/{id}/reject
func handleAdminSignupRequestReject(store *signuprequests.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		adminID, ok := auth.UserFromContext(r.Context())
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		id, err := uuid.Parse(chi.URLParam(r, "id"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid id"})
			return
		}
		if store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "signup requests disabled"})
			return
		}
		row, err := store.Reject(r.Context(), id, adminID)
		if err != nil {
			if errors.Is(err, signuprequests.ErrNotPending) {
				writeJSON(w, http.StatusConflict, map[string]any{"error": "request not pending"})
				return
			}
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"request": toSignupRequestRow(row)})
	}
}

// sendApprovalEmail composes the plaintext + HTML body and dispatches
// via email. Magic-link rather than invite-code so the requester
// can click straight through to a signup form with their email
// already filled in.
func sendApprovalEmail(ctx context.Context, mailer *email.Client, to, link string) error {
	if mailer == nil {
		return email.ErrNotConfigured
	}
	subject := "You're in: finish your Rivolt signup"
	// Same-domain redirect (served by GET /discord) so the email's links align with the sender domain.
	const discordURL = "https://rivolt.dev/discord"
	text := "Hi,\n\n" +
		"Here is your link to finish creating your Rivolt account.\n\n" +
		"Click this link to finish signing up (it'll prefill your email\n" +
		"so you only need to pick a password):\n\n" +
		"    " + link + "\n\n" +
		"The link is single-use and expires in 14 days.\n\n" +
		"Join the Rivolt community on Discord for help, feedback, and\n" +
		"early access to new features:\n\n" +
		"    " + discordURL + "\n\n" +
		"— Rivolt (support@rivolt.dev)\n"
	return mailer.Send(ctx, email.Message{
		To:      to,
		Subject: subject,
		Text:    text,
		HTML:    emailshell.FromTextCTA(subject, text, "Finish signup", link),
	})
}

// autoApprove is the automatic approval of email signup requests.
type autoApprove struct {
	// capOK reports whether a new account fits under the signup cap now.
	capOK func(ctx context.Context) (bool, error)
	// userExists reports whether an account already uses the email.
	userExists func(ctx context.Context, email string) (bool, error)
	// send mails the signup link (the Cloudflare email client in production).
	send    func(ctx context.Context, to, link string) error
	baseURL string
	now     func() time.Time
	// wg, when set, counts in-flight background sends (tests wait on it).
	wg *sync.WaitGroup
	// metrics, when set, counts the mails sent.
	metrics *metrics.Metrics
}

// Per address: at most this many requests in autoWindow get a link, so the
// public form cannot be used to mail one inbox repeatedly.
const (
	autoMaxPerEmail = 3
	autoWindow      = 24 * time.Hour
)

// try handles the request when it can be approved automatically and returns
// true; false means "not handled, take the normal pending path". Every
// handled answer has the same shape, so the response never reveals whether
// the address already has an account or was throttled.
func (a *autoApprove) try(w http.ResponseWriter, r *http.Request, store *signuprequests.Store, logger *slog.Logger, reqEmail, message string) bool {
	ctx := r.Context()
	ok, err := a.capOK(ctx)
	if err != nil || !ok {
		return false // over the cap (or unknown): the request waits for an admin
	}
	reply := func() { writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "auto_approved": true}) }
	if exists, err := a.userExists(ctx, reqEmail); err == nil && exists {
		reply() // already registered: nothing to send, same answer
		return true
	}
	now := time.Now()
	if a.now != nil {
		now = a.now()
	}
	if n, err := store.CountSince(ctx, reqEmail, now.Add(-autoWindow)); err == nil && n >= autoMaxPerEmail {
		reply() // throttled: no further email
		return true
	}
	req, err := store.Create(ctx, reqEmail, message)
	if errors.Is(err, signuprequests.ErrAlreadyPending) {
		// An earlier request (made over the cap) is still waiting: approve it.
		var id uuid.UUID
		if id, err = store.PendingID(ctx, reqEmail); err == nil {
			req.ID = id
		}
	}
	if err != nil {
		if logger != nil {
			logger.WarnContext(ctx, "auto-approve: create failed",
				slog.String("email_hash", logging.IDHash(reqEmail)), slog.String("err", logging.ScrubErr(err)))
		}
		return false
	}
	row, err := store.ApproveWithToken(ctx, req.ID, uuid.Nil, 0)
	if err != nil {
		if logger != nil {
			logger.WarnContext(ctx, "auto-approve: approve failed",
				slog.String("email_hash", logging.IDHash(reqEmail)), slog.String("err", logging.ScrubErr(err)))
		}
		reply() // same answer; the request exists and an admin can approve it
		return true
	}
	token := ""
	if row.SignupToken != nil {
		token = *row.SignupToken
	}
	// Reply first and mail in the background, so how long the answer takes
	// does not depend on whether a mail was sent (an address with an account
	// answers without one). The send gets its own bounded context: the
	// request's ends with the reply.
	to, link := row.Email, signupLink(a.baseURL, token)
	if a.wg != nil {
		a.wg.Add(1)
	}
	go func() {
		if a.wg != nil {
			defer a.wg.Done()
		}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		err := a.send(sctx, to, link)
		countSignupMail(a.metrics, "auto", err)
		if err != nil && logger != nil {
			logger.WarnContext(sctx, "auto-approve: email failed",
				slog.String("email_hash", logging.IDHash(reqEmail)), slog.String("err", logging.ScrubErr(err)))
		}
	}()
	reply()
	return true
}
