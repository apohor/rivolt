package api

// Admin user-management handlers. Mounted under /api/admin/* with
// requireAdminMW; assume role='admin' on the caller. Errors map
// to plain JSON {"error": "..."} so the SPA can show a toast
// without a special parser.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/flags"
	"github.com/apohor/rivolt/internal/idp"
	"github.com/apohor/rivolt/internal/rivian"
	"github.com/apohor/rivolt/internal/secrets"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// sessionRefresher is the subset of *rivian.LiveClient that can force a
// fresh a-sess/csrf and re-probe the account. Type-asserted (not on the
// Account interface) so the mock client, which has no CSRF concern,
// stays unaffected — the admin button reports "not supported" for it.
type sessionRefresher interface {
	RefreshSession(ctx context.Context) error
	SetNeedsReauth(needs bool, reason string)
	Snapshot() rivian.Session
}

// handleAdminUsersList — GET /api/admin/users
//
// One page of users (newest first, keyset ?cursor=), searched (?q=) and
// filtered (?f=) in the database, with the chip counts on the first page of
// an unsearched list; or, with ?ids=, those users' rows (at most
// db.MaxAdminUsersPage). Never the whole table.
func handleAdminUsersList(d *sql.DB, f *flags.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "db unavailable"})
			return
		}
		// purge_enabled: the inactive-account purge will act on someone (not
		// off, not a dry run), so the UI can tell a scheduled date from a
		// rehearsal. Each row's purge_at is the job's own schedule.
		ps := f.InactiveAccountPurge()
		purgeEnabled := !ps.DryRun && (ps.All || len(ps.Users) > 0)
		qs := r.URL.Query()

		// ?ids=a,b,c: those users' rows (names for the audit log and flag
		// pickers, one user's page).
		if raw := strings.TrimSpace(qs.Get("ids")); raw != "" {
			var ids []uuid.UUID
			for _, s := range strings.Split(raw, ",") {
				id, err := uuid.Parse(strings.TrimSpace(s))
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": "ids must be user ids"})
					return
				}
				ids = append(ids, id)
			}
			if len(ids) > db.MaxAdminUsersPage {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("at most %d ids", db.MaxAdminUsersPage)})
				return
			}
			users, err := db.AdminUsersByID(r.Context(), d, ids)
			if err != nil {
				slog.ErrorContext(r.Context(), "admin users: lookup by id failed", "ids", len(ids), "err", err.Error())
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not read the users"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"users": users, "purge_enabled": purgeEnabled})
			return
		}

		// Otherwise one page: ?q= search, ?f= filter, ?limit= (default 50), ?cursor=.
		limit := 50
		if s := qs.Get("limit"); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 || n > db.MaxAdminUsersPage {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("limit must be 1 to %d", db.MaxAdminUsersPage)})
				return
			}
			limit = n
		}
		cursor := qs.Get("cursor")
		page, err := db.ListUsersPageForAdmin(r.Context(), d, db.AdminUsersQuery{
			Q: qs.Get("q"), Filter: db.ParseAdminUserFilter(qs.Get("f")), Limit: limit, Cursor: cursor,
		})
		if errors.Is(err, db.ErrBadCursor) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad cursor"})
			return
		}
		if err != nil {
			slog.ErrorContext(r.Context(), "admin users: list page failed", "filter", string(db.ParseAdminUserFilter(qs.Get("f"))), "search", qs.Get("q") != "", "err", err.Error())
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not list users"})
			return
		}
		resp := map[string]any{"users": page.Users, "purge_enabled": purgeEnabled}
		if page.NextCursor != "" {
			resp["next_cursor"] = page.NextCursor
		}
		// The chip counts come with the first page of an unsearched list
		// only: they count every user, so a search or the next page doesn't
		// change them, and the client keeps the ones it has.
		if cursor == "" && strings.TrimSpace(qs.Get("q")) == "" {
			counts, err := db.CountUsersForAdmin(r.Context(), d)
			if err != nil {
				slog.ErrorContext(r.Context(), "admin users: counts failed", "err", err.Error())
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not count users"})
				return
			}
			resp["counts"] = counts
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

// handleAdminUserCreate — POST /api/admin/users
// Body: {"email": "...", "display_name": "...", "role": "user"|"admin", "disabled": bool}
//
// Email is the canonical identifier (matches Kratos's identity
// schema, which registers email as the password credential
// identifier). The rivolt row's stable internal handle (`username`)
// is derived from the email local-part, so the deterministic
// UUIDv5 stays consistent across logins. `display_name` is
// optional — defaults to email — so admins can add a teammate
// without inventing a label. Older callers may still send
// `username` explicitly; if present it overrides the local-part
// derivation, but new code should not.
//
// `disabled: true` lets an admin pre-block an account before the
// user has ever signed in (e.g. revoking access for a departing
// employee whose IdP entry is still alive). The auth Middleware
// disabled-gate refuses to mint a session for the row.
//
// When an idp.UserProvider is wired in (Kratos), the handler also
// provisions the user in the IdP, generates a one-time random
// password, and returns it in the 201 response under `password`.
// The plaintext is shown to the admin once and never persisted on
// rivolt's side — the admin is responsible for delivering it to
// the user out-of-band. If IdP provisioning fails AFTER the rivolt
// row is created, we delete the rivolt row to avoid leaving a
// half-provisioned account, then surface the error.
func handleAdminUserCreate(d *sql.DB, ac idp.UserProvider, log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "db unavailable"})
			return
		}
		var body struct {
			Username    string `json:"username"`
			Email       string `json:"email"`
			DisplayName string `json:"display_name"`
			Role        string `json:"role"`
			Disabled    bool   `json:"disabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid body"})
			return
		}
		body.Email = strings.ToLower(strings.TrimSpace(body.Email))
		body.Username = strings.TrimSpace(body.Username)
		body.DisplayName = strings.TrimSpace(body.DisplayName)
		// Email is required. Derive a stable rivolt-side handle from
		// the local-part when the caller doesn't supply one (new
		// shape) and default display_name to the email so the form
		// only really needs one field plus role.
		if body.Email == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "email is required"})
			return
		}
		if body.Username == "" {
			body.Username = emailLocalPart(body.Email)
		}
		if body.DisplayName == "" {
			body.DisplayName = body.Email
		}
		id, err := db.CreateUser(r.Context(), d, body.Username, body.Email, body.DisplayName, body.Role)
		if err != nil {
			if errors.Is(err, db.ErrUserExists) {
				writeJSON(w, http.StatusConflict, map[string]any{"error": "user already exists"})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		// Apply the optional disabled flag in a follow-up
		// UPDATE. CreateUser intentionally doesn't take it as
		// a parameter so the bootstrap-admin trigger can't see
		// the column on INSERT — keeping the create path
		// minimal makes the trigger logic easier to reason
		// about.
		if body.Disabled {
			if err := db.SetDisabled(r.Context(), d, id, true); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
		}
		resp := map[string]any{"id": id.String()}
		if ac != nil && ac.Enabled() {
			pwd, err := ac.CreateUserGeneratePassword(r.Context(), idp.CreateRequest{
				Username:    body.Username,
				Email:       body.Email,
				DisplayName: body.DisplayName,
				Role:        body.Role,
			})
			if err != nil && pwd == "" {
				if derr := db.DeleteUser(r.Context(), d, id); derr != nil && log != nil {
					log.Error("admin: rollback after idp create failed",
						"id", id.String(), "err", derr.Error())
				}
				writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
				return
			}
			if err != nil && log != nil {
				log.Warn("admin: idp create partially failed (user written, sync may be delayed)",
					"id", id.String(), "err", err.Error())
			}
			resp["password"] = pwd
			resp["idp_provisioned"] = true
		} else {
			resp["idp_provisioned"] = false
		}
		writeJSON(w, http.StatusCreated, resp)
	}
}

// handleAdminUserSetDisabled — POST /api/admin/users/{id}/disabled
// Body: {"disabled": bool}
//
// Disabling a user revokes every existing session on the next
// request (the auth Middleware re-checks on each call). Refuses
// to disable the caller (an admin can't lock themselves out;
// ask another admin) and refuses to disable the last admin
// (would orphan the install). Same guards as the role demote /
// delete endpoints, on purpose — these are three flavours of
// the same "remove privilege" operation.
func handleAdminUserSetDisabled(d *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "db unavailable"})
			return
		}
		target, err := uuid.Parse(chi.URLParam(r, "id"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid user id"})
			return
		}
		var body struct {
			Disabled bool `json:"disabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid body"})
			return
		}
		caller, ok := auth.UserFromContext(r.Context())
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		if body.Disabled && caller == target {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "cannot disable your own account"})
			return
		}
		if body.Disabled {
			role, err := db.RoleFor(r.Context(), d, target)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			if role == "admin" {
				n, err := db.CountAdmins(r.Context(), d)
				if err != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
					return
				}
				if n <= 1 {
					writeJSON(w, http.StatusConflict, map[string]any{"error": "cannot disable the last admin"})
					return
				}
			}
		}
		if err := db.SetDisabled(r.Context(), d, target, body.Disabled); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// handleAdminUserSetRole — POST /api/admin/users/{id}/role
// Body: {"role": "user" | "admin"}.
//
// Refuses to demote the last remaining admin — that would lock
// the install out of every /api/admin/* surface (including this
// one). Self-demotion is allowed as long as another admin
// exists; the SPA still warns about it.
func handleAdminUserSetRole(d *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "db unavailable"})
			return
		}
		uid, err := uuid.Parse(chi.URLParam(r, "id"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid user id"})
			return
		}
		var body struct {
			Role string `json:"role"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid body"})
			return
		}
		// Refuse to demote the last admin. We check before the
		// UPDATE because doing it after would race with another
		// admin doing the same thing — the second writer would
		// see "1 admin" and proceed.
		if body.Role == "user" {
			cur, err := db.RoleFor(r.Context(), d, uid)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			if cur == "admin" {
				n, err := db.CountAdmins(r.Context(), d)
				if err != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
					return
				}
				if n <= 1 {
					writeJSON(w, http.StatusConflict, map[string]any{"error": "cannot demote the last admin"})
					return
				}
			}
		}
		if err := db.SetRole(r.Context(), d, uid, body.Role); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// handleAdminUserDelete — DELETE /api/admin/users/{id}
//
// Cascade-deletes the user via FK ON DELETE CASCADE. Refuses to
// delete the caller (an admin can't suicide; ask a different
// admin) and refuses to delete the last admin.
//
// Also removes the user from the IdP backend (Kratos) when one is
// wired in. Best-effort: if the rivolt-side delete succeeds but
// IdP removal fails, the operation returns 200 — leaving an orphan
// IdP entry that no longer matches a rivolt user (and therefore
// can't sign in past the
// EnsureUser bootstrap gate). The error is logged so the admin
// can clean up via the script.
func handleAdminUserDelete(d *sql.DB, ac idp.UserProvider, apple preDeleter, purge func(context.Context, uuid.UUID), log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "db unavailable"})
			return
		}
		target, err := uuid.Parse(chi.URLParam(r, "id"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid user id"})
			return
		}
		caller, ok := auth.UserFromContext(r.Context())
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		if caller == target {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "cannot delete your own account"})
			return
		}
		role, err := db.RoleFor(r.Context(), d, target)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		if role == "admin" {
			n, err := db.CountAdmins(r.Context(), d)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			if n <= 1 {
				writeJSON(w, http.StatusConflict, map[string]any{"error": "cannot delete the last admin"})
				return
			}
		}
		// Resolve the username BEFORE the cascade delete so we
		// can still tell the IdP who to drop after the rivolt
		// row is gone.
		var username string
		if ac != nil && ac.Enabled() {
			u, uerr := db.RawUsernameByID(r.Context(), d, target)
			if uerr != nil && log != nil {
				log.Warn("admin: lookup username for idp delete failed",
					"id", target.String(), "err", uerr.Error())
			}
			username = u
		}
		// Runs to the end even if the client goes away (see accountWriteContext).
		delCtx, cancel := accountWriteContext(r)
		defer cancel()
		// Before the cascade: it removes the kept Apple token and the Stripe customer record.
		pre := apple
		if pre == nil {
			pre = preDeleters{}
		}
		if err := pre.BeforeDelete(delCtx, target); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": preDeleteFailedMessage})
			return
		}
		if err := db.DeleteUserAccount(delCtx, d, target); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		if purge != nil {
			purge(delCtx, target)
		}
		resp := map[string]any{"ok": true}
		status, msg := deleteFromIdP(delCtx, d, ac, username, log)
		resp["idp"] = status
		if msg != "" {
			resp["idp_error"] = msg
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

// handleAdminUserDetail — GET /api/admin/users/{id}
//
// Returns the full per-user bundle: identity, Rivian connection
// state, lifetime activity rollups, vehicles with telemetry recency,
// signup origin. Rendered by the admin drawer as a one-screen
// "is this user healthy?" view.
func handleAdminUserDetail(d *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "db unavailable"})
			return
		}
		target, err := uuid.Parse(chi.URLParam(r, "id"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid user id"})
			return
		}
		detail, err := db.GetUserDetailForAdmin(r.Context(), d, target)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		if detail == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "user not found"})
			return
		}
		writeJSON(w, http.StatusOK, detail)
	}
}

// handleAdminUserSyncRivian — POST /api/admin/users/{id}/sync-rivian
//
// Force-runs primeUserVehicles for the target user from the calling
// pod's AccountRegistry. Used to seed the vehicles table for users
// who connected Rivian before the eager-prime fix shipped, without
// asking them to reload the app. Idempotent — re-running on a user
// who already has rows just refreshes their metadata.
func handleAdminUserSyncRivian(reg rivian.AccountRegistry, d *sql.DB, log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireRivianActions(w) {
			return
		}
		if reg == nil || d == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "rivian or db unavailable"})
			return
		}
		target, err := uuid.Parse(chi.URLParam(r, "id"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid user id"})
			return
		}
		lc := reg.For(target)
		if lc == nil && rivian.NoStandingTokens(reg) {
			writeUnheld(w)
			return
		}
		if lc == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "no rivian client for user"})
			return
		}
		if !lc.Authenticated() {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "user has no active rivian session"})
			return
		}
		_, _ = primeUserVehicles(r.Context(), lc, d, target, log) // best effort; it logs its own failures
		var n int
		if err := d.QueryRowContext(r.Context(),
			`SELECT COUNT(*) FROM vehicles WHERE user_id = $1`, target,
		).Scan(&n); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "vehicle_count": n})
	}
}

// handleAdminUserRefreshRivianSession — POST /api/admin/users/{id}/refresh-rivian-session
//
// Manual counterpart to the auto-heal in the Rivian client: forces a
// fresh a-sess/csrf for the target user and probes the account. If the
// probe succeeds the stored userSessionToken is still good (the failure
// was a stale csrf), so we clear needs_reauth and persist the refreshed
// session. If it fails, the u-sess is genuinely dead — no refresh can
// fix that (verified against the Owner App), and the user must
// re-authenticate with password + OTP.
func handleAdminUserRefreshRivianSession(reg rivian.AccountRegistry, store *secrets.Store, d *sql.DB, log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireRivianActions(w) {
			return
		}
		if reg == nil || d == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "rivian or db unavailable"})
			return
		}
		target, err := uuid.Parse(chi.URLParam(r, "id"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid user id"})
			return
		}
		lc := reg.For(target)
		if lc == nil && rivian.NoStandingTokens(reg) {
			writeUnheld(w)
			return
		}
		if lc == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "no rivian client for user"})
			return
		}
		if !lc.Authenticated() {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "user has no stored rivian session to refresh"})
			return
		}
		sr, ok := lc.(sessionRefresher)
		if !ok {
			writeJSON(w, http.StatusNotImplemented, map[string]any{"error": "session refresh not supported for this client"})
			return
		}
		if err := sr.RefreshSession(r.Context()); err != nil {
			// u-sess is dead — surface the upstream class so the admin
			// knows it's re-auth, not a transient blip.
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":      false,
				"healed":  false,
				"message": "Session could not be refreshed - the user must re-authenticate with password + OTP.",
				"error":   err.Error(),
			})
			return
		}
		// Probe succeeded: the session is salvageable. Clear the flag in
		// Postgres and this pod's memory, and persist the refreshed
		// a-sess/csrf so peers pick it up.
		sr.SetNeedsReauth(false, "")
		if err := db.SetNeedsReauth(r.Context(), d, target, ""); err != nil {
			log.Warn("refresh-rivian-session: clear needs_reauth", "user_id", target.String(), "err", err.Error())
		}
		if store != nil {
			if ver, err := secrets.SaveRivianSessionVersioned(r.Context(), store, target, sr.Snapshot()); err != nil {
				log.Warn("refresh-rivian-session: persist snapshot", "user_id", target.String(), "err", err.Error())
			} else {
				learnStoredVersion(sr, ver)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"healed":  true,
			"message": "Session refreshed - recording resumed without re-authentication.",
		})
	}
}
