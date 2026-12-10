package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// The admin Vehicles list: every vehicle, newest first, paged by (created_at,
// id) on vehicles_created_at_id_idx (migration 0134). Per-row columns are
// read for the page's rows only. No VIN, no location, no money: the owner,
// the model, how fresh its data is, whether a pod streams it, whether it is
// driving or charging now (admin_live.go) and its last reported power state.

// AdminVehicleFilter is one of the list's filter chips.
type AdminVehicleFilter string

const (
	AdminVehiclesAll       AdminVehicleFilter = "all"
	AdminVehiclesStreaming AdminVehicleFilter = "streaming" // a pod holds a live subscription lease
	AdminVehiclesQuiet     AdminVehicleFilter = "quiet"     // streaming, but no data for NoDataAfter
	AdminVehiclesCharging  AdminVehicleFilter = "charging"  // charging now (admin_live.go)
	AdminVehiclesDriving   AdminVehicleFilter = "driving"   // driving now (admin_live.go)
)

// ErrBadFilter is a filter the list doesn't have.
var ErrBadFilter = errors.New("bad filter")

// MaxAdminVehiclesPage is the largest page.
const MaxAdminVehiclesPage = 100

// AdminVehicleRow is one vehicle in the list.
type AdminVehicleRow struct {
	ID         uuid.UUID  `json:"id"`
	RivianID   string     `json:"rivian_id"`
	UserID     uuid.UUID  `json:"user_id"`
	Model      string     `json:"model,omitempty"`
	ModelYear  int        `json:"model_year,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	LastDataAt *time.Time `json:"last_data_at,omitempty"`
	Pod        string     `json:"pod,omitempty"` // the pod streaming it (a live lease)
	Streaming  bool       `json:"streaming"`
	OpenCharge bool       `json:"open_charge"` // charging now: an open live charge written within LiveMaxAge
	Driving    bool       `json:"driving"`     // driving now: an open live drive written within LiveMaxAge
	// PowerState is the newest frame's power state (sleep, standby, ready, go; "" when the frame has none).
	PowerState string `json:"power_state,omitempty"`
	SleepSafe  bool   `json:"sleep_safe"`
	Quiet      bool   `json:"quiet"` // streaming with no data for NoDataAfter
}

// AdminVehiclesPage is one page; Next is the cursor for the following one ("" at the end).
type AdminVehiclesPage struct {
	Vehicles []AdminVehicleRow `json:"vehicles"`
	Next     string            `json:"next,omitempty"`
	Now      *AdminFleetNow    `json:"now,omitempty"` // the header counts, on the first page only
}

// ListVehiclesPageForAdmin returns one page. after is a Next cursor or "".
// sleepSafe reports the flag for a Rivian vehicle id (nil: never).
func ListVehiclesPageForAdmin(ctx context.Context, d *sql.DB, f AdminVehicleFilter, after string, limit int, sleepSafe func(string) bool) (AdminVehiclesPage, error) {
	if limit <= 0 || limit > MaxAdminVehiclesPage {
		limit = 50
	}
	q, args, err := adminVehiclesQuery(f, after, limit)
	if err != nil {
		return AdminVehiclesPage{}, err
	}
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return AdminVehiclesPage{}, fmt.Errorf("admin vehicles: %w", err)
	}
	defer rows.Close()
	out := AdminVehiclesPage{Vehicles: []AdminVehicleRow{}}
	for rows.Next() {
		var r AdminVehicleRow
		var last sql.NullTime
		var pod sql.NullString
		if err := rows.Scan(&r.ID, &r.RivianID, &r.UserID, &r.Model, &r.ModelYear, &r.CreatedAt, &last, &r.PowerState, &pod, &r.OpenCharge, &r.Driving, &r.Quiet); err != nil {
			return AdminVehiclesPage{}, fmt.Errorf("admin vehicles: %w", err)
		}
		if last.Valid {
			t := last.Time
			r.LastDataAt = &t
		}
		r.Pod, r.Streaming = pod.String, pod.Valid
		if sleepSafe != nil {
			r.SleepSafe = sleepSafe(r.RivianID)
		}
		out.Vehicles = append(out.Vehicles, r)
	}
	if err := rows.Err(); err != nil {
		return AdminVehiclesPage{}, err
	}
	if len(out.Vehicles) > limit {
		out.Vehicles = out.Vehicles[:limit]
		last := out.Vehicles[limit-1]
		out.Next = encodeCursor(last.CreatedAt, last.ID)
	}
	return out, nil
}

// adminVehiclesQuery is the page query: the page CTE walks
// vehicles_created_at_id_idx from the cursor and stops after limit+1 rows (the
// extra row says whether there is a next page); the per-row reads join only
// those rows.
func adminVehiclesQuery(f AdminVehicleFilter, after string, limit int) (string, []any, error) {
	args := []any{limit + 1, pgInterval(NoDataAfter), pgInterval(LiveMaxAge)}
	where := []string{"TRUE"}
	if after != "" {
		at, id, err := decodeCursor(after)
		if err != nil {
			return "", nil, err
		}
		args = append(args, at, id)
		where = append(where, fmt.Sprintf("(v.created_at, v.id) < ($%d, $%d)", len(args)-1, len(args)))
	}
	switch f {
	case AdminVehiclesStreaming:
		where = append(where, `v.rivian_vehicle_id IN (SELECT vehicle_id FROM subscription_leases WHERE expires_at > now())`)
	case AdminVehiclesQuiet:
		where = append(where, `v.rivian_vehicle_id IN (SELECT vehicle_id FROM subscription_leases WHERE expires_at > now())
			AND COALESCE((SELECT at FROM vehicle_state WHERE vehicle_id = v.id ORDER BY at DESC LIMIT 1), '-infinity') < now() - $2::interval`)
	case AdminVehiclesCharging:
		// From the open rows (a partial index), not a probe per vehicle: the set is a few rows however many vehicles there are.
		where = append(where, `(v.user_id, v.id) IN (`+liveCharges("$3")+`)`)
	case AdminVehiclesDriving:
		where = append(where, `(v.user_id, v.id) IN (`+liveDrives("$3")+`)`)
	case AdminVehiclesAll, "":
	default:
		return "", nil, ErrBadFilter
	}
	q := `
WITH page AS (
  SELECT v.id, v.rivian_vehicle_id, v.user_id, COALESCE(v.model, ''), COALESCE(v.model_year, 0), v.created_at
    FROM vehicles v
   WHERE ` + strings.Join(where, " AND ") + `
   ORDER BY v.created_at DESC, v.id DESC
   LIMIT $1
)
SELECT p.*,
       s.at,
       COALESCE(s.power_state, ''),
       l.pod_id,
       ` + vehicleCharging("p.user_id", "p.id", "$3") + `,
       ` + vehicleDriving("p.user_id", "p.id", "$3") + `,
       (l.pod_id IS NOT NULL AND COALESCE(s.at, '-infinity') < now() - $2::interval)
  FROM page p
  LEFT JOIN LATERAL (SELECT at, power_state FROM vehicle_state WHERE vehicle_id = p.id ORDER BY at DESC LIMIT 1) s ON TRUE
  LEFT JOIN subscription_leases l ON l.vehicle_id = p.rivian_vehicle_id AND l.expires_at > now()
 ORDER BY p.created_at DESC, p.id DESC`
	return q, args, nil
}

// AdminFleetNow is how many vehicles are streaming, driving and charging now, and how many streamed ones are quiet:
// the Vehicles page's header and status line. Each count reads only the open rows or the live leases, never every
// vehicle. Each counts vehicle rows, the rows its filter lists: one Rivian vehicle linked to two accounts is two rows,
// and two streamed (vehicles_rivian_vehicle_id_idx, 0141). Quiet is the "No data" filter's predicate, per vehicle.
type AdminFleetNow struct {
	Streaming       int `json:"streaming"`
	Driving         int `json:"driving"`
	Charging        int `json:"charging"`
	Quiet           int `json:"quiet"`
	QuietAfterHours int `json:"quiet_after_hours"` // NoDataAfter, the quiet threshold
}

// fleetNowQuery is the header counts' query ($1 LiveMaxAge, $2 NoDataAfter); the EXPLAIN check reads the same string.
// The quiet count probes the newest vehicle_state row of each streamed vehicle only (the quiet filter's predicate).
var fleetNowQuery = `
SELECT (SELECT count(*) FROM vehicles v WHERE v.rivian_vehicle_id IN (SELECT vehicle_id FROM subscription_leases WHERE expires_at > now())),
       (SELECT count(*) FROM vehicles v WHERE v.rivian_vehicle_id IN (SELECT vehicle_id FROM subscription_leases WHERE expires_at > now())
           AND COALESCE((SELECT at FROM vehicle_state WHERE vehicle_id = v.id ORDER BY at DESC LIMIT 1), '-infinity') < now() - $2::interval),
       (SELECT count(*) FROM (SELECT DISTINCT user_id, vehicle_id FROM (` + liveDrives("$1") + `) d) dd),
       (SELECT count(*) FROM (SELECT DISTINCT user_id, vehicle_id FROM (` + liveCharges("$1") + `) c) cc)`

// CountFleetNowForAdmin returns the header counts.
func CountFleetNowForAdmin(ctx context.Context, d *sql.DB) (AdminFleetNow, error) {
	c := AdminFleetNow{QuietAfterHours: int(NoDataAfter / time.Hour)}
	err := d.QueryRowContext(ctx, fleetNowQuery, pgInterval(LiveMaxAge), pgInterval(NoDataAfter)).Scan(&c.Streaming, &c.Quiet, &c.Driving, &c.Charging)
	if err != nil {
		return c, fmt.Errorf("admin fleet now: %w", err)
	}
	return c, nil
}
