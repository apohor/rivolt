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
// the model, how fresh its data is, whether a pod streams it, and whether a
// live charge is open.

// AdminVehicleFilter is one of the list's filter chips.
type AdminVehicleFilter string

const (
	AdminVehiclesAll       AdminVehicleFilter = "all"
	AdminVehiclesStreaming AdminVehicleFilter = "streaming" // a pod holds a live subscription lease
	AdminVehiclesQuiet     AdminVehicleFilter = "quiet"     // streaming, but no data for NoDataAfter
	AdminVehiclesCharging  AdminVehicleFilter = "charging"  // a live charge is open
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
	OpenCharge bool       `json:"open_charge"`
	SleepSafe  bool       `json:"sleep_safe"`
	Quiet      bool       `json:"quiet"` // streaming with no data for NoDataAfter
}

// AdminVehiclesPage is one page; Next is the cursor for the following one ("" at the end).
type AdminVehiclesPage struct {
	Vehicles []AdminVehicleRow `json:"vehicles"`
	Next     string            `json:"next,omitempty"`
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
		if err := rows.Scan(&r.ID, &r.RivianID, &r.UserID, &r.Model, &r.ModelYear, &r.CreatedAt, &last, &pod, &r.OpenCharge, &r.Quiet); err != nil {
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
	args := []any{limit + 1, pgInterval(NoDataAfter)}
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
		where = append(where, `EXISTS (SELECT 1 FROM charges c WHERE c.user_id = v.user_id AND c.vehicle_id = v.id AND c.source = 'live'
			AND c.final_state IN ('charging_active', 'charging_ready', 'charging_connecting', 'waiting_on_charger'))`)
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
       l.pod_id,
       EXISTS (SELECT 1 FROM charges c WHERE c.user_id = p.user_id AND c.vehicle_id = p.id AND c.source = 'live'
               AND c.final_state IN ('charging_active', 'charging_ready', 'charging_connecting', 'waiting_on_charger')),
       (l.pod_id IS NOT NULL AND COALESCE(s.at, '-infinity') < now() - $2::interval)
  FROM page p
  LEFT JOIN LATERAL (SELECT at FROM vehicle_state WHERE vehicle_id = p.id ORDER BY at DESC LIMIT 1) s ON TRUE
  LEFT JOIN subscription_leases l ON l.vehicle_id = p.rivian_vehicle_id AND l.expires_at > now()
 ORDER BY p.created_at DESC, p.id DESC`
	return q, args, nil
}
