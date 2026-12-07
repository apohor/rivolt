package api

import (
	"database/sql"
	"net/http"

	"github.com/apohor/rivolt/internal/deployconfig"
)

// GET /api/admin/config/deploy: the RIVOLT_* settings each server process
// started with in the last week (internal/deployconfig), newest first. Read
// only; the values live in Git. Hidden settings come without a value.
func handleAdminDeployConfig(d *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if d == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "db unavailable"})
			return
		}
		reports, err := deployconfig.Latest(r.Context(), d)
		if err != nil {
			serverError(w, r, "admin deploy config", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"reports": reports, "keep_days": int(deployconfig.Keep.Hours() / 24), "max": deployconfig.MaxReports,
		})
	}
}
