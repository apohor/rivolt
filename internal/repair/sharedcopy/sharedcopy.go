// Package sharedcopy backfills a shared vehicle's gap: the drives and charges one account's vehicle row recorded while another
// account that holds the same Rivian vehicle recorded nothing (Dec 5: the lease subscribed under one account only, before every
// account that holds a vehicle recorded it).
//
// It copies only rows that started inside the gap, from the source vehicle row to the target vehicle row, and only for two rows of
// the same Rivian vehicle under different accounts. A copied row is the target account's own: what the source account entered or
// owns is not copied (notes, tags, overrides, saved locations, Rivian receipts), the place (home or away) is the target account's,
// and a charge priced at the source account's home rate or by hand is priced again for the target account (by the caller's
// Price). A price that is the charger's (Rivian's bill, a network rate or estimate) is the same for both accounts and is kept.
//
// Rows that overlap a row the target already has, that are still open, or whose external id the target already holds are skipped
// with a reason. Every copied row carries metadata.shared_backfill = {batch, from}: Undo deletes a batch, and only rows of it.
package sharedcopy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Vehicle is one vehicle row.
type Vehicle struct {
	ID       uuid.UUID
	UserID   uuid.UUID
	RivianID string
}

// LoadPair reads the two vehicle rows and checks they are the same Rivian vehicle under two accounts.
func LoadPair(ctx context.Context, d *sql.DB, from, to uuid.UUID) (src, dst Vehicle, err error) {
	load := func(id uuid.UUID) (Vehicle, error) {
		v := Vehicle{ID: id}
		err := d.QueryRowContext(ctx, `SELECT user_id, rivian_vehicle_id FROM vehicles WHERE id = $1`, id).Scan(&v.UserID, &v.RivianID)
		if errors.Is(err, sql.ErrNoRows) {
			return v, fmt.Errorf("vehicle row %s: not found", id.String()[:8])
		}
		return v, err
	}
	if src, err = load(from); err != nil {
		return
	}
	if dst, err = load(to); err != nil {
		return
	}
	switch {
	case src.ID == dst.ID:
		err = errors.New("--from and --to are the same vehicle row")
	case src.RivianID == "" || src.RivianID != dst.RivianID:
		err = errors.New("the two vehicle rows are not the same Rivian vehicle")
	case src.UserID == dst.UserID:
		err = errors.New("the two vehicle rows belong to the same account")
	}
	return
}

// Drive is a source drive to copy.
type Drive struct {
	ID         uuid.UUID
	ExternalID string
	StartedAt  time.Time
	EndedAt    time.Time
	DistanceMi float64
}

// Charge is a source charge to copy, with the target's price and place filled by Plan.
type Charge struct {
	ID             uuid.UUID
	ExternalID     string
	StartedAt      time.Time
	EndedAt        time.Time
	EnergyKWh      float64
	MaxPowerKW     float64
	ActiveSeconds  float64
	Lat, Lon       sql.NullFloat64
	CostSource     string // the source row's
	SourceCost     float64
	Reprice        bool    // the source price was the source account's (home rate, by hand, none): priced again
	Cost           float64 // the target's, when Reprice
	PricePerKWh    float64
	Currency       string
	NewCostSource  string // "" leaves it unpriced
	Place          string // "home", "away" or "" (no position, or the target has no home)
	NetworkConfirm bool   // the source account had confirmed the network: the target's copy is an estimate again
}

// Account prices and places a charge for the target account. Price fills Cost, PricePerKWh, Currency and NewCostSource on a charge
// whose Reprice is set (leave NewCostSource empty for none); Place returns "home", "away" or "".
type Account struct {
	Price func(c *Charge)
	Place func(lat, lon float64) string
}

// Plan is what a run would copy and what it skips.
type Plan struct {
	Src, Dst     Vehicle
	Since, Until time.Time
	Drives       []Drive
	Charges      []Charge
	Skipped      map[string]int // "drive: reason" / "charge: reason" -> count
}

// Count is the number of rows the run inserts.
func (p *Plan) Count() int { return len(p.Drives) + len(p.Charges) }

// Digest is the sha256 of what the run inserts: the pair, the window, and every row with the price and place it gets.
func (p *Plan) Digest() string {
	var lines []string
	lines = append(lines, fmt.Sprintf("pair|%s|%s|%s|%s", p.Src.ID, p.Dst.ID, p.Since.UTC().Format(time.RFC3339), p.Until.UTC().Format(time.RFC3339)))
	for _, d := range p.Drives {
		lines = append(lines, fmt.Sprintf("drive|%s|%s", d.ID, d.ExternalID))
	}
	for _, c := range p.Charges {
		lines = append(lines, fmt.Sprintf("charge|%s|%s|%t|%.4f|%.6f|%s|%s|%s", c.ID, c.ExternalID, c.Reprice, c.Cost, c.PricePerKWh, c.Currency,
			c.NewCostSource, c.Place))
	}
	sort.Strings(lines[1:])
	h := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(h[:])
}

// vendorPriced are the cost sources that are the charger's price, the same for every account: kept as they are.
var vendorPriced = map[string]bool{"rivian": true, "network_estimate": true, "observed_estimate": true}

// openCharge are the final states of a charge still in progress.
const openCharge = `('charging_active','charging_ready','charging_connecting','waiting_on_charger')`

// MakePlan reads the source rows that started in [since, until) and decides each.
func MakePlan(ctx context.Context, d *sql.DB, src, dst Vehicle, since, until time.Time, acct Account) (*Plan, error) {
	if !since.Before(until) {
		return nil, errors.New("--since must be before --until")
	}
	if until.After(time.Now()) {
		return nil, errors.New("--until is in the future")
	}
	p := &Plan{Src: src, Dst: dst, Since: since.UTC(), Until: until.UTC(), Skipped: map[string]int{}}

	drows, err := d.QueryContext(ctx, `
		SELECT s.id, s.external_id, s.started_at, s.ended_at, COALESCE(s.distance_mi, 0),
		       COALESCE(s.metadata->>'open', '') = 'true' AS open,
		       EXISTS (SELECT 1 FROM drives t WHERE t.vehicle_id = $2 AND t.external_id = s.external_id) AS dup,
		       EXISTS (SELECT 1 FROM drives t WHERE t.vehicle_id = $2 AND t.started_at < s.ended_at AND t.ended_at > s.started_at) AS overlap
		  FROM drives s
		 WHERE s.vehicle_id = $1 AND s.source = 'live' AND s.started_at >= $3 AND s.started_at < $4
		 ORDER BY s.started_at`, src.ID, dst.ID, p.Since, p.Until)
	if err != nil {
		return nil, fmt.Errorf("drives: %w", err)
	}
	for drows.Next() {
		var r Drive
		var open, dup, overlap bool
		if err := drows.Scan(&r.ID, &r.ExternalID, &r.StartedAt, &r.EndedAt, &r.DistanceMi, &open, &dup, &overlap); err != nil {
			drows.Close()
			return nil, err
		}
		switch {
		case open:
			p.Skipped["drive: still open"]++
		case dup:
			p.Skipped["drive: the target has its external id"]++
		case overlap:
			p.Skipped["drive: overlaps a drive the target has"]++
		case r.EndedAt.After(p.Until):
			p.Skipped["drive: ends after --until"]++
		default:
			p.Drives = append(p.Drives, r)
		}
	}
	if err := drows.Close(); err != nil {
		return nil, err
	}

	crows, err := d.QueryContext(ctx, `
		SELECT s.id, s.external_id, s.started_at, s.ended_at, COALESCE(s.energy_added_kwh, 0), COALESCE(s.max_power_kw, 0),
		       COALESCE(s.active_seconds, 0), s.lat, s.lon, COALESCE(s.cost_source, ''), COALESCE(s.cost, 0)::float8,
		       COALESCE(s.network_state, '') = 'confirmed',
		       COALESCE(s.final_state, '') IN `+openCharge+` AS open,
		       EXISTS (SELECT 1 FROM charges t WHERE t.vehicle_id = $2 AND t.external_id = s.external_id) AS dup,
		       EXISTS (SELECT 1 FROM charges t WHERE t.vehicle_id = $2 AND t.started_at < s.ended_at AND t.ended_at > s.started_at) AS overlap
		  FROM charges s
		 WHERE s.vehicle_id = $1 AND s.source = 'live' AND s.started_at >= $3 AND s.started_at < $4
		 ORDER BY s.started_at`, src.ID, dst.ID, p.Since, p.Until)
	if err != nil {
		return nil, fmt.Errorf("charges: %w", err)
	}
	for crows.Next() {
		var c Charge
		var open, dup, overlap bool
		if err := crows.Scan(&c.ID, &c.ExternalID, &c.StartedAt, &c.EndedAt, &c.EnergyKWh, &c.MaxPowerKW, &c.ActiveSeconds, &c.Lat, &c.Lon,
			&c.CostSource, &c.SourceCost, &c.NetworkConfirm, &open, &dup, &overlap); err != nil {
			crows.Close()
			return nil, err
		}
		switch {
		case open:
			p.Skipped["charge: still open"]++
			continue
		case dup:
			p.Skipped["charge: the target has its external id"]++
			continue
		case overlap:
			p.Skipped["charge: overlaps a charge the target has"]++
			continue
		case c.EndedAt.After(p.Until):
			p.Skipped["charge: ends after --until"]++
			continue
		}
		if c.Lat.Valid && c.Lon.Valid && acct.Place != nil {
			c.Place = acct.Place(c.Lat.Float64, c.Lon.Float64)
		}
		if !vendorPriced[c.CostSource] {
			c.Reprice = true
			if acct.Price != nil && c.EnergyKWh > 0 {
				acct.Price(&c)
			}
		}
		p.Charges = append(p.Charges, c)
	}
	if err := crows.Close(); err != nil {
		return nil, err
	}
	return p, nil
}

// marker is the metadata every copied row carries.
func marker(batch, from uuid.UUID) string {
	b, _ := json.Marshal(map[string]any{"shared_backfill": map[string]string{"batch": batch.String(), "from": from.String()}})
	return string(b)
}

// Inserted is one row a run wrote: its kind ("drive" or "charge"), the new row's id and the source row's id.
type Inserted struct {
	Kind         string
	ID, SourceID uuid.UUID
}

// Apply re-plans, refuses unless the plan still matches the approved count and digest, and inserts every row in one transaction. sink
// gets every inserted row before the commit (the CSV backup); its error rolls back.
func Apply(ctx context.Context, d *sql.DB, src, dst Vehicle, since, until time.Time, acct Account, batch uuid.UUID, expectCount int, expectSHA string,
	sink func([]Inserted) error) (int, error) {
	p, err := MakePlan(ctx, d, src, dst, since, until, acct)
	if err != nil {
		return 0, err
	}
	if p.Count() != expectCount || p.Digest() != expectSHA {
		return 0, fmt.Errorf("the plan changed since the approved dry run: %d rows, sha256 %s (approved %d, %s)", p.Count(), p.Digest(), expectCount, expectSHA)
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	meta := marker(batch, src.ID)
	var done []Inserted
	for _, r := range p.Drives {
		var id uuid.UUID
		err := tx.QueryRowContext(ctx, `
			INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, start_soc_pct, end_soc_pct, start_odometer_mi,
			       end_odometer_mi, distance_mi, start_lat, start_lon, end_lat, end_lon, max_speed_mph, avg_speed_mph, source, tags, metadata,
			       energy_used_kwh, route_polyline, trailer)
			SELECT $1, $2, external_id, started_at, ended_at, start_soc_pct, end_soc_pct, start_odometer_mi,
			       end_odometer_mi, distance_mi, start_lat, start_lon, end_lat, end_lon, max_speed_mph, avg_speed_mph, source, '{}', metadata || $4::jsonb,
			       energy_used_kwh, route_polyline, trailer
			  FROM drives WHERE id = $3 AND vehicle_id = $5
			ON CONFLICT (vehicle_id, external_id) DO NOTHING
			RETURNING id`, dst.UserID, dst.ID, r.ID, meta, src.ID).Scan(&id)
		if err != nil {
			return 0, fmt.Errorf("drive %s: %w", r.ID.String()[:8], err)
		}
		done = append(done, Inserted{Kind: "drive", ID: id, SourceID: r.ID})
	}
	for _, c := range p.Charges {
		var cost, rate, cur, cs any
		if c.Reprice {
			if c.NewCostSource != "" {
				cost, rate, cur, cs = c.Cost, c.PricePerKWh, c.Currency, c.NewCostSource
			}
		}
		var id uuid.UUID
		err := tx.QueryRowContext(ctx, `
			INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, start_soc_pct, end_soc_pct, energy_added_kwh,
			       miles_added, max_power_kw, avg_power_kw, session_type, final_state, lat, lon, source, cost, currency, price_per_kwh, tags,
			       metadata, thermal_kwh, active_seconds, cost_source, network, place, rivian_charger, network_state, network_confidence,
			       network_evidence, estimate_month, estimate_url, charge_limit_pct)
			SELECT $1, $2, external_id, started_at, ended_at, start_soc_pct, end_soc_pct, energy_added_kwh,
			       miles_added, max_power_kw, avg_power_kw, session_type, final_state, lat, lon, source,
			       CASE WHEN $6::boolean THEN $7::numeric ELSE cost END,
			       CASE WHEN $6 THEN $9::text ELSE currency END,
			       CASE WHEN $6 THEN $8::numeric ELSE price_per_kwh END,
			       '{}', metadata || $4::jsonb, thermal_kwh, active_seconds,
			       CASE WHEN $6 THEN $10::text ELSE cost_source END,
			       CASE WHEN $6 THEN NULL ELSE network END,
			       NULLIF($11::text, ''), rivian_charger,
			       CASE WHEN $6 THEN NULL WHEN network_state = 'confirmed' THEN 'estimated' ELSE network_state END,
			       CASE WHEN $6 THEN NULL ELSE network_confidence END,
			       CASE WHEN $6 THEN NULL ELSE network_evidence END,
			       CASE WHEN $6 THEN NULL ELSE estimate_month END,
			       CASE WHEN $6 THEN NULL ELSE estimate_url END,
			       charge_limit_pct
			  FROM charges WHERE id = $3 AND vehicle_id = $5
			ON CONFLICT (vehicle_id, external_id) DO NOTHING
			RETURNING id`,
			dst.UserID, dst.ID, c.ID, meta, src.ID, c.Reprice, cost, rate, cur, cs, c.Place).Scan(&id)
		if err != nil {
			return 0, fmt.Errorf("charge %s: %w", c.ID.String()[:8], err)
		}
		done = append(done, Inserted{Kind: "charge", ID: id, SourceID: c.ID})
	}
	if sink != nil {
		if err := sink(done); err != nil {
			return 0, fmt.Errorf("backup: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(done), nil
}

// UndoCount is how many rows of batch are on the target vehicle row.
func UndoCount(ctx context.Context, d *sql.DB, dst uuid.UUID, batch uuid.UUID) (drives, charges int, err error) {
	err = d.QueryRowContext(ctx, `
		SELECT (SELECT count(*) FROM drives WHERE vehicle_id = $1 AND metadata->'shared_backfill'->>'batch' = $2),
		       (SELECT count(*) FROM charges WHERE vehicle_id = $1 AND metadata->'shared_backfill'->>'batch' = $2)`,
		dst, batch.String()).Scan(&drives, &charges)
	return
}

// Undo deletes the batch's rows from the target vehicle row, in one transaction.
func Undo(ctx context.Context, d *sql.DB, dst uuid.UUID, batch uuid.UUID) (int, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	n := 0
	for _, t := range []string{"drives", "charges"} {
		res, err := tx.ExecContext(ctx, `DELETE FROM `+t+` WHERE vehicle_id = $1 AND metadata->'shared_backfill'->>'batch' = $2`, dst, batch.String())
		if err != nil {
			return 0, err
		}
		k, _ := res.RowsAffected()
		n += int(k)
	}
	return n, tx.Commit()
}

// UndoDigest is the sha256 an undo's apply must name: the target row, the batch and the counts its dry run saw.
func UndoDigest(dst, batch uuid.UUID, drives, charges int) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("undo|%s|%s|%d|%d", dst, batch, drives, charges)))
	return hex.EncodeToString(h[:])
}
