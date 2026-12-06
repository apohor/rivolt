package api

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/db"
)

// The admin user page's Timeline and Sessions:
//
//	GET  /api/admin/users/{id}/timeline?before=&limit=   newest first; next_before (time~kind~key) pages
//	GET  /api/admin/users/{id}/sessions                   live sessions (no token, no IP)
//	POST /api/admin/users/{id}/sessions/{sid}/revoke      audited (user.session_revoke)
//	GET  /api/admin/users/{id}/errors                     reauth gate, failed imports, receipts sync
//
// Read only except the revoke, and all on the system pool: these read another
// user's rows.

func adminTarget(w http.ResponseWriter, r *http.Request, d *sql.DB) (uuid.UUID, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if d == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "db unavailable"})
		return uuid.Nil, false
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid user id"})
		return uuid.Nil, false
	}
	return id, true
}

func handleAdminUserTimeline(d *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := adminTarget(w, r, d)
		if !ok {
			return
		}
		var cur db.TimelineCursor
		if s := r.URL.Query().Get("before"); s != "" {
			c, err := db.ParseTimelineCursor(s)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "before must be a next_before value"})
				return
			}
			cur = c
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > db.TimelineMax {
			limit = 50
		}
		items, last, err := db.AdminUserTimeline(r.Context(), d, user, cur, limit)
		if err != nil {
			serverError(w, r, "admin user timeline", err)
			return
		}
		var next any
		if len(items) == limit {
			next = last.String() // UTC, so it survives a query string unescaped by hand
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_before": next})
	}
}

func handleAdminUserSessions(d *sql.DB, canRevoke bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := adminTarget(w, r, d)
		if !ok {
			return
		}
		items, err := db.AdminUserSessions(r.Context(), d, user)
		if err != nil {
			serverError(w, r, "admin user sessions", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "can_revoke": canRevoke})
	}
}

type sessionRevoker interface {
	RevokeOwned(ctx context.Context, userID, id uuid.UUID) (bool, error)
}

func handleAdminUserSessionRevoke(s sessionRevoker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		user, err := uuid.Parse(chi.URLParam(r, "id"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid user id"})
			return
		}
		sid, err := uuid.Parse(chi.URLParam(r, "sid"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid session id"})
			return
		}
		done, err := s.RevokeOwned(r.Context(), user, sid)
		if err != nil {
			serverError(w, r, "admin session revoke", err)
			return
		}
		if !done {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "no such live session for this user"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"revoked": true})
	}
}

// handleAdminUserErrors — GET /api/admin/users/{id}/errors: what is failing for the account now (the
// Rivian reauth gate, failed imports, the receipts sync). Error texts are cut to 300 characters.
func handleAdminUserErrors(d *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := adminTarget(w, r, d)
		if !ok {
			return
		}
		e, err := db.AdminUserErrorsFor(r.Context(), d, user)
		if err != nil {
			serverError(w, r, "admin user errors", err)
			return
		}
		if e == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "user not found"})
			return
		}
		writeJSON(w, http.StatusOK, e)
	}
}
