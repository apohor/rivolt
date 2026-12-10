package api

import (
	"database/sql"
	"net/http"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/flags"
)

// requireTripPlannerEnabledMW 404s requests when the trip-planner
// feature flag is off. Returns 404 (not 403) so a disabled planner
// looks identical to a deploy that never had the route — matches
// what the SPA expects when it stops rendering the link.
func requireTripPlannerEnabledMW(store *flags.Store) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if store == nil || !store.TripPlanner().Enabled {
				http.NotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// handleSignupCapGet returns the current cap state plus the live
// user count so the admin UI can render "N of M seats used"
// without a second round trip.
func handleSignupCapGet(store *flags.Store, d *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if store == nil {
			http.Error(w, "flags store unavailable", http.StatusServiceUnavailable)
			return
		}
		used, err := db.CountUsers(r.Context(), d)
		if err != nil {
			http.Error(w, "count users: "+err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"signup_cap": store.SignupCap(),
			"used":       used,
		})
	}
}
