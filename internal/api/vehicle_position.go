package api

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/rivian"
)

// maxPositionAge is how old the truck's last GPS fix may be and still count as
// where it is now. A parked truck often sends no new fix for days (asleep, or
// indoors); an older fix is still where it is when it has not driven since
// (see parkedSince), and is then marked last-known.
const maxPositionAge = 12 * time.Hour

// driveEndSlack is how long after the last fix a drive may end and still be the
// drive that ended there: the last fix often comes just before the truck is put
// in park and the drive is closed.
const driveEndSlack = 10 * time.Minute

// vehiclePos is the truck's last reading: where it is and how charged.
// LastKnown: the fix is older than maxPositionAge, and the truck has not driven
// since, so it is where the truck was parked.
type vehiclePos struct {
	VehicleID string    `json:"vehicle_id"`
	Lat       float64   `json:"lat"`
	Lon       float64   `json:"lon"`
	SoC       float64   `json:"soc"`
	At        time.Time `json:"at"`
	LastKnown bool      `json:"last_known,omitempty"`
}

// startKind is what the planner may start from, given the fix's age and whether
// the truck drove after it.
type startKind int

const (
	startNone      startKind = iota // no usable fix: the person picks a starting place
	startFresh                      // a recent fix: where the truck is
	startLastKnown                  // an old fix, no drive since: where the truck was parked
)

// startFrom is the rule, kept apart from where its inputs come from. fixAt is
// the zero time when there is no fix. droveSince is called only for an old fix;
// an error from it counts as having driven (never start from a spot the truck
// may have left).
func startFrom(fixAt, now time.Time, droveSince func(time.Time) (bool, error)) startKind {
	if fixAt.IsZero() || fixAt.After(now.Add(time.Hour)) {
		return startNone
	}
	if now.Sub(fixAt) <= maxPositionAge {
		return startFresh
	}
	if droveSince == nil {
		return startNone
	}
	if drove, err := droveSince(fixAt); err != nil || drove {
		return startNone
	}
	return startLastKnown
}

// droveSinceSQL: any recorded drive of this truck that started after the fix, or
// ended more than driveEndSlack after it.
const droveSinceSQL = `
	SELECT EXISTS (
	  SELECT 1 FROM drives d
	   WHERE d.user_id = $1
	     AND d.vehicle_id = (SELECT id FROM vehicles WHERE user_id = $1 AND rivian_vehicle_id = $2 LIMIT 1)
	     AND (d.started_at > $3 OR d.ended_at > $4))`

func droveSinceFix(ctx context.Context, pool *sql.DB, uid uuid.UUID, vehicleID string) func(time.Time) (bool, error) {
	if pool == nil {
		return nil
	}
	return func(fixAt time.Time) (bool, error) {
		var drove bool
		err := pool.QueryRowContext(ctx, droveSinceSQL, uid, vehicleID, fixAt, fixAt.Add(driveEndSlack)).Scan(&drove)
		return drove, err
	}
}

// currentPosition is the truck's latest position and charge: the per-pod
// monitor cache first (the freshest), then the newest recorded state row when
// another replica holds the lease or the cache has no position (a truck that
// has slept since this pod started). At is the time of the GPS fix. ok is false
// when there is no reading with a position, or the fix is old and the truck has
// driven since (startFrom).
func currentPosition(ctx context.Context, mon *rivian.StateMonitor, pool *sql.DB, uid uuid.UUID, vehicleID string, now time.Time) (vehiclePos, bool) {
	if vehicleID == "" {
		return vehiclePos{}, false
	}
	var best vehiclePos
	have := false
	if mon != nil {
		if st, _ := mon.Latest(vehicleID); st != nil && (st.Latitude != 0 || st.Longitude != 0) {
			at := st.LocationFixAt
			if at.IsZero() {
				at = st.At
			}
			best, have = vehiclePos{VehicleID: vehicleID, Lat: st.Latitude, Lon: st.Longitude, SoC: st.BatteryLevelPct, At: at.UTC()}, true
		}
	}
	if !have && pool != nil {
		var lat, lon, soc sql.NullFloat64
		var at time.Time
		err := pool.QueryRowContext(ctx, `
			SELECT lat, lon, battery_level_pct, COALESCE(location_fix_at, at)
			  FROM vehicle_state
			 WHERE user_id = $1
			   AND vehicle_id = (SELECT id FROM vehicles WHERE user_id = $1 AND rivian_vehicle_id = $2 LIMIT 1)
			   AND lat IS NOT NULL AND lon IS NOT NULL
			 ORDER BY at DESC
			 LIMIT 1`, uid, vehicleID).Scan(&lat, &lon, &soc, &at)
		if err == nil && lat.Valid && lon.Valid && soc.Valid && (lat.Float64 != 0 || lon.Float64 != 0) {
			best, have = vehiclePos{VehicleID: vehicleID, Lat: lat.Float64, Lon: lon.Float64, SoC: soc.Float64, At: at.UTC()}, true
		}
	}
	if !have || best.Lat < -90 || best.Lat > 90 || best.Lon < -180 || best.Lon > 180 || best.SoC <= 0 || best.SoC > 100 {
		return vehiclePos{}, false
	}
	switch startFrom(best.At, now, droveSinceFix(ctx, pool, uid, vehicleID)) {
	case startFresh:
		return best, true
	case startLastKnown:
		best.LastKnown = true
		return best, true
	}
	return vehiclePos{}, false
}

// vehiclePositionFor is currentPosition; tests replace it.
var vehiclePositionFor = currentPosition

// noPosition answers 409: planning from the truck's position was asked for and
// there is no recent reading to plan from. The wording is growth's.
func noPosition(w http.ResponseWriter) {
	writeJSON(w, http.StatusConflict, map[string]any{
		"error": "Your truck's position isn't available right now. Rivolt needs a recent reading from the truck to re-plan. Try again once it's awake.",
		"class": "no_position",
	})
}

// fromPosition is the reading a plan started from, echoed so the SPA can say
// "from your truck's position, as of ...".
// LastKnown is set when the fix is old and the truck has not driven since.
type fromPosition struct {
	Lat       float64   `json:"lat"`
	Lon       float64   `json:"lon"`
	SoC       float64   `json:"soc"`
	At        time.Time `json:"at"`
	LastKnown bool      `json:"last_known,omitempty"`
}

func (p vehiclePos) echo() *fromPosition {
	return &fromPosition{Lat: p.Lat, Lon: p.Lon, SoC: p.SoC, At: p.At, LastKnown: p.LastKnown}
}

// handlePlanStart is GET /api/trips/start/{vehicleID}: where a plan from the
// truck starts, by the same rule the planner uses (currentPosition), so the web
// and the iPhone say the same thing in the From row. {"position": null} when
// there is none: the person picks a starting place.
func handlePlanStart(mon *rivian.StateMonitor, pool *sql.DB, uid uuid.UUID) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pos, ok := vehiclePositionFor(r.Context(), mon, pool, uid, chi.URLParam(r, "vehicleID"), time.Now())
		var out planStartResponse
		if ok {
			out.Position = pos.echo()
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// planStartResponse is GET /api/trips/start/{vehicleID}'s answer; Position nil: no start.
type planStartResponse struct {
	Position *fromPosition `json:"position"`
}
