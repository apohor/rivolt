package api

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/apohor/rivolt/internal/db"
)

// The admin site's fleet-wide Activity pages:
//
//	GET /api/admin/fleet/activity?before=&limit=   Live feed of the last 24 h, newest first; next_before pages
//	GET /api/admin/fleet/errors                    failure counts by kind with the latest affected accounts
//	GET /api/admin/fleet/pods                      how the streamed vehicles are split across the pods now
//
// Read only, no-store, on the system pool: they read every account's rows.

func handleAdminFleetActivity(d *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if d == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "db unavailable"})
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
		items, last, err := db.AdminActivity(r.Context(), d, cur, limit)
		if errors.Is(err, db.ErrBadCursor) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "before must be a next_before value"})
			return
		}
		if err != nil {
			serverError(w, r, "admin fleet activity", err)
			return
		}
		var next any
		if len(items) == limit {
			next = last.String()
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items": items, "next_before": next, "window_hours": int(db.ActivityWindow.Hours()),
		})
	}
}

func handleAdminFleetErrors(d *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if d == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "db unavailable"})
			return
		}
		kinds, err := db.AdminFleetErrors(r.Context(), d)
		if err != nil {
			serverError(w, r, "admin fleet errors", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"kinds":               kinds,
			"sample":              db.FleetErrorSample,
			"import_window_hours": int(db.FailedImportsWindow.Hours()),
			"no_data_after_hours": int(db.NoDataAfter.Hours()),
			"stuck_after_minutes": int(db.StuckSessionAfter.Minutes()),
		})
	}
}

func handleAdminFleetPods(d *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if d == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "db unavailable"})
			return
		}
		pods, err := db.AdminFleetPods(r.Context(), d)
		if err != nil {
			serverError(w, r, "admin fleet pods", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"pods": pods.Pods, "unheld": pods.Unheld,
			"seen_within_seconds": int(db.PodSeenWithin.Seconds()), "moved_within_hours": int(db.MovedWithin.Hours()),
		})
	}
}
