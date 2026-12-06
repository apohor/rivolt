package api

import (
	"errors"
	"net/http"
	"strconv"

	"database/sql"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/flags"
)

// handleAdminVehicles — GET /api/admin/vehicles?filter=&after=&limit=: every vehicle, newest first, with
// owner, model, data freshness, streaming pod, open live charge and sleep-safe (internal/db/admin_vehicles_page.go).
func handleAdminVehicles(d *sql.DB, fl *flags.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if d == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "db unavailable"})
			return
		}
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		var sleepSafe func(string) bool
		if fl != nil {
			ss := fl.SleepSafe()
			sleepSafe = ss.Covers
		}
		page, err := db.ListVehiclesPageForAdmin(r.Context(), d, db.AdminVehicleFilter(q.Get("filter")), q.Get("after"), limit, sleepSafe)
		if errors.Is(err, db.ErrBadCursor) || errors.Is(err, db.ErrBadFilter) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		if err != nil {
			serverError(w, r, "admin vehicles", err)
			return
		}
		writeJSON(w, http.StatusOK, page)
	}
}
