// Package sharedcopy backfills a shared vehicle's gap: the drives and charges one account's vehicle row recorded while another
// account that holds the same Rivian vehicle recorded nothing (Dec 5: the lease subscribed under one account only, before every
// account that holds a vehicle recorded it).
//
// It copies only rows that started inside the gap, from the source vehicle row to the target vehicle row, and only for two rows of
// the same Rivian vehicle under different accounts, and only rows that started after the target's vehicle row was created (before it
// the target account did not hold the truck). A copied row is the target account's own: what the source account entered or owns is
// not copied (notes, tags, overrides, saved locations, its Rivian receipts and what they corrected, other repairs' markers), the
// place (home or away) is the target account's, and every price is the target account's (the caller's Price) except Rivian's own
// session price. A network or typical public price comes from the source account's settings and memberships, so it is not kept.
//
// Rows that overlap a row the target already has, that are still open, or whose external id the target already holds are skipped
// with a reason. Every copied row carries metadata.shared_backfill = {batch, from}: Undo deletes a batch, and only rows of it.
//
// A repair announces nothing: the inserts call no close hook, the marker keeps a copied row out of the milestone totals
// (ledger SharedCopy, api liveOnlyInput), so no later close or catch-up pushes a milestone the copy reached, and a copied row
// does not make a vehicle recently active for the milestone catch-up (milestones Vehicles).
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
	ID        uuid.UUID
	UserID    uuid.UUID
	RivianID  string
	CreatedAt time.Time
}

// Querier is a pool or a transaction.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// LoadPair reads the two vehicle rows and checks they are the same Rivian vehicle under two accounts.
func LoadPair(ctx context.Context, d *sql.DB, from, to uuid.UUID) (src, dst Vehicle, err error) {
	load := func(id uuid.UUID) (Vehicle, error) {
		v := Vehicle{ID: id}
		err := d.QueryRowContext(ctx, `SELECT user_id, rivian_vehicle_id, created_at FROM vehicles WHERE id = $1`, id).Scan(&v.UserID, &v.RivianID, &v.CreatedAt)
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
	UpdatedAt  time.Time
	StartedAt  time.Time
	EndedAt    time.Time
	DistanceMi float64
}

// Charge is a source charge to copy, with the target's price and place filled by Plan.
type Charge struct {
	ID             uuid.UUID
	ExternalID     string
	UpdatedAt      time.Time
	StartedAt      time.Time
	EndedAt        time.Time
	EnergyKWh      float64 // the recorder's own energy (a receipt's correction is the source account's)
	MaxPowerKW     float64
	ActiveSeconds  float64
	Lat, Lon       sql.NullFloat64
	CostSource     string // the source row's
	SourceCost     float64
	Reprice        bool    // every price but Rivian's session price is the source account's: priced again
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

// stripKeys are the metadata keys a copy drops: the source account's receipt correction, other repairs' markers (their restores work
// by row id, so a copy must not look repaired), a copy marker and the live-drive flag.
const stripKeys = `- 'energy_source' - 'energy_recorded_kwh' - 'avg_power_recorded_kw' - 'cost_recorded' - 'cost_applied' - 'receipt_started_at'
	- 'receipt_ended_at' - 'stretched_repair' - 'energy_repair' - 'stale_open_closed' - 'repair' - 'shared_backfill' - 'open'`

// recordedEnergy and recordedAvgPower are the recorder's own values of a charge whose energy a receipt corrected (as
// receipts.restoreEnergySQL puts them back).
const (
	recordedEnergy   = `CASE WHEN s.metadata->>'energy_source' = 'rivian_receipt' THEN COALESCE((s.metadata->>'energy_recorded_kwh')::float8, s.energy_added_kwh) ELSE s.energy_added_kwh END`
	recordedAvgPower = `CASE WHEN s.metadata->>'energy_source' = 'rivian_receipt' THEN COALESCE((s.metadata->>'avg_power_recorded_kw')::float8, s.avg_power_kw) ELSE s.avg_power_kw END`
)

// Plan is what a run would copy and what it skips.
type Plan struct {
	Src, Dst     Vehicle
	Since, Until time.Time
	From         time.Time // the later of Since and the target vehicle row's creation: rows that started before it are not copied
	Drives       []Drive
	Charges      []Charge
	Skipped      map[string]int // "drive: reason" / "charge: reason" -> count
}

// Count is the number of rows the run inserts.
func (p *Plan) Count() int { return len(p.Drives) + len(p.Charges) }

// Digest is the sha256 of what the run inserts: the pair, the window, and every row (with its last update, so a source row that
// changed after the approved dry run changes it) with the price and place it gets.
func (p *Plan) Digest() string {
	var lines []string
	lines = append(lines, fmt.Sprintf("pair|%s|%s|%s|%s", p.Src.ID, p.Dst.ID, p.Since.UTC().Format(time.RFC3339), p.Until.UTC().Format(time.RFC3339)))
	for _, d := range p.Drives {
		lines = append(lines, fmt.Sprintf("drive|%s|%s|%s", d.ID, d.ExternalID, d.UpdatedAt.UTC().Format(time.RFC3339Nano)))
	}
	for _, c := range p.Charges {
		lines = append(lines, fmt.Sprintf("charge|%s|%s|%s|%t|%.4f|%.6f|%s|%s|%s", c.ID, c.ExternalID, c.UpdatedAt.UTC().Format(time.RFC3339Nano),
			c.Reprice, c.Cost, c.PricePerKWh, c.Currency, c.NewCostSource, c.Place))
	}
	sort.Strings(lines[1:])
	h := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(h[:])
}

// vendorPriced are the cost sources that are the same for every account holding the truck: Rivian's own session price. Network
// rates and typical public prices are looked up with the account's settings and memberships, so they are priced again.
var vendorPriced = map[string]bool{"rivian": true}

// openCharge are the final states of a charge still in progress.
const openCharge = `('charging_active','charging_ready','charging_connecting','waiting_on_charger')`

// MakePlan reads the source rows that started in [since, until) and decides each.
func MakePlan(ctx context.Context, d Querier, src, dst Vehicle, since, until time.Time, acct Account) (*Plan, error) {
	if !since.Before(until) {
		return nil, errors.New("--since must be before --until")
	}
	if until.After(time.Now()) {
		return nil, errors.New("--until is in the future")
	}
	p := &Plan{Src: src, Dst: dst, Since: since.UTC(), Until: until.UTC(), From: since.UTC(), Skipped: map[string]int{}}
	if dst.CreatedAt.After(p.From) {
		p.From = dst.CreatedAt.UTC()
	}

	drows, err := d.QueryContext(ctx, `
		SELECT s.id, s.external_id, s.updated_at, s.started_at, s.ended_at, COALESCE(s.distance_mi, 0),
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
		if err := drows.Scan(&r.ID, &r.ExternalID, &r.UpdatedAt, &r.StartedAt, &r.EndedAt, &r.DistanceMi, &open, &dup, &overlap); err != nil {
			drows.Close()
			return nil, err
		}
		switch {
		case r.StartedAt.Before(p.From):
			p.Skipped["drive: started before the target's vehicle row existed"]++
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
		SELECT s.id, s.external_id, s.updated_at, s.started_at, s.ended_at, COALESCE(`+recordedEnergy+`, 0), COALESCE(s.max_power_kw, 0),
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
		if err := crows.Scan(&c.ID, &c.ExternalID, &c.UpdatedAt, &c.StartedAt, &c.EndedAt, &c.EnergyKWh, &c.MaxPowerKW, &c.ActiveSeconds, &c.Lat, &c.Lon,
			&c.CostSource, &c.SourceCost, &c.NetworkConfirm, &open, &dup, &overlap); err != nil {
			crows.Close()
			return nil, err
		}
		switch {
		case c.StartedAt.Before(p.From):
			p.Skipped["charge: started before the target's vehicle row existed"]++
			continue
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
//
// The plan and the inserts run in one REPEATABLE READ transaction: the inserts copy the very source rows the digest covers. A target row
// written meanwhile fails an insert on the unique or overlap constraints, which rolls the run back.
func Apply(ctx context.Context, d *sql.DB, src, dst Vehicle, since, until time.Time, acct Account, batch uuid.UUID, expectCount int, expectSHA string,
	sink func([]Inserted) error) (int, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	p, err := MakePlan(ctx, tx, src, dst, since, until, acct)
	if err != nil {
		return 0, err
	}
	if p.Count() != expectCount || p.Digest() != expectSHA {
		return 0, fmt.Errorf("the plan changed since the approved dry run: %d rows, sha256 %s (approved %d, %s)", p.Count(), p.Digest(), expectCount, expectSHA)
	}
	meta := marker(batch, src.ID)
	var done []Inserted
	for _, r := range p.Drives {
		var id uuid.UUID
		err := tx.QueryRowContext(ctx, `
			INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, start_soc_pct, end_soc_pct, start_odometer_mi,
			       end_odometer_mi, distance_mi, start_lat, start_lon, end_lat, end_lon, max_speed_mph, avg_speed_mph, source, tags, metadata,
			       energy_used_kwh, route_polyline, trailer)
			SELECT $1, $2, external_id, started_at, ended_at, start_soc_pct, end_soc_pct, start_odometer_mi,
			       end_odometer_mi, distance_mi, start_lat, start_lon, end_lat, end_lon, max_speed_mph, avg_speed_mph, source, '{}',
			       (metadata `+stripKeys+`) || $4::jsonb,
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
			SELECT $1, $2, s.external_id, s.started_at, s.ended_at, s.start_soc_pct, s.end_soc_pct, `+recordedEnergy+`,
			       s.miles_added, s.max_power_kw, `+recordedAvgPower+`, s.session_type, s.final_state, s.lat, s.lon, s.source,
			       CASE WHEN $6::boolean THEN $7::numeric ELSE cost END,
			       CASE WHEN $6 THEN $9::text ELSE currency END,
			       CASE WHEN $6 THEN $8::numeric ELSE price_per_kwh END,
			       '{}', (metadata `+stripKeys+`) || $4::jsonb, thermal_kwh, active_seconds,
			       CASE WHEN $6 THEN $10::text ELSE cost_source END,
			       CASE WHEN $6 THEN NULL ELSE network END,
			       NULLIF($11::text, ''), rivian_charger,
			       CASE WHEN $6 THEN NULL WHEN network_state = 'confirmed' THEN 'estimated' ELSE network_state END,
			       CASE WHEN $6 THEN NULL ELSE network_confidence END,
			       CASE WHEN $6 THEN NULL ELSE network_evidence END,
			       CASE WHEN $6 THEN NULL ELSE estimate_month END,
			       CASE WHEN $6 THEN NULL ELSE estimate_url END,
			       charge_limit_pct
			  FROM charges s WHERE s.id = $3 AND s.vehicle_id = $5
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

// UndoPlan is what an undo of batch would delete from the target vehicle row, and the rows it must not delete: rows the target
// account or the app changed since the copy (any update moves updated_at; notes, overrides, a price set by hand, a confirmed network,
// a matched receipt are all updates) and charges other rows now depend on (pack health samples, restamps, a receipt's link).
type UndoPlan struct {
	Drives, Charges []uuid.UUID
	Blocked         map[string]int // reason -> count
}

// Digest is the sha256 an undo's apply must name: the target row, the batch and the ids its dry run would delete.
func (u *UndoPlan) Digest(dst, batch uuid.UUID) string {
	lines := []string{fmt.Sprintf("undo|%s|%s", dst, batch)}
	for _, id := range u.Drives {
		lines = append(lines, "drive|"+id.String())
	}
	for _, id := range u.Charges {
		lines = append(lines, "charge|"+id.String())
	}
	sort.Strings(lines[1:])
	h := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(h[:])
}

// MakeUndoPlan reads the batch's rows; lock locks them (FOR UPDATE, inside the undo's transaction).
func MakeUndoPlan(ctx context.Context, q Querier, dst, batch uuid.UUID, lock bool) (*UndoPlan, error) {
	forUpdate := ""
	if lock {
		forUpdate = " FOR UPDATE"
	}
	u := &UndoPlan{Blocked: map[string]int{}}
	rows, err := q.QueryContext(ctx, `
		SELECT id, updated_at > created_at FROM drives
		 WHERE vehicle_id = $1 AND metadata->'shared_backfill'->>'batch' = $2 ORDER BY id`+forUpdate, dst, batch.String())
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id uuid.UUID
		var changed bool
		if err := rows.Scan(&id, &changed); err != nil {
			rows.Close()
			return nil, err
		}
		if changed {
			u.Blocked["drive: changed since the copy"]++
			continue
		}
		u.Drives = append(u.Drives, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	rows, err = q.QueryContext(ctx, `
		SELECT c.id, c.updated_at > c.created_at,
		       EXISTS (SELECT 1 FROM vehicle_pack_health_samples h WHERE h.charge_id = c.id)
		    OR EXISTS (SELECT 1 FROM charge_restamps r WHERE r.charge_id = c.id)
		    OR EXISTS (SELECT 1 FROM rivian_receipts r WHERE r.charge_id = c.id)
		  FROM charges c
		 WHERE c.vehicle_id = $1 AND c.metadata->'shared_backfill'->>'batch' = $2 ORDER BY c.id`+forUpdate, dst, batch.String())
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id uuid.UUID
		var changed, linked bool
		if err := rows.Scan(&id, &changed, &linked); err != nil {
			rows.Close()
			return nil, err
		}
		switch {
		case changed:
			u.Blocked["charge: changed since the copy"]++
		case linked:
			u.Blocked["charge: other rows depend on it (pack health, restamp, receipt)"]++
		default:
			u.Charges = append(u.Charges, id)
		}
	}
	return u, rows.Close()
}

// Undo deletes the batch's rows from the target vehicle row in one transaction, after locking them and checking the plan still
// matches the approved digest. It refuses while any row is blocked: those need a decision, not a delete.
func Undo(ctx context.Context, d *sql.DB, dst, batch uuid.UUID, expectSHA string) (int, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	u, err := MakeUndoPlan(ctx, tx, dst, batch, true)
	if err != nil {
		return 0, err
	}
	if len(u.Blocked) > 0 {
		return 0, fmt.Errorf("rows changed or linked since the copy: %v", u.Blocked)
	}
	if u.Digest(dst, batch) != expectSHA {
		return 0, errors.New("the batch changed since the approved dry run")
	}
	n := 0
	for t, ids := range map[string][]uuid.UUID{"drives": u.Drives, "charges": u.Charges} {
		if len(ids) == 0 {
			continue
		}
		strs := make([]string, len(ids))
		for i, id := range ids {
			strs[i] = id.String()
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM `+t+` WHERE vehicle_id = $1 AND id = ANY($2::uuid[])`, dst, "{"+strings.Join(strs, ",")+"}")
		if err != nil {
			return 0, err
		}
		k, _ := res.RowsAffected()
		if int(k) != len(ids) {
			return 0, fmt.Errorf("%s: deleted %d rows, want %d", t, k, len(ids))
		}
		n += int(k)
	}
	return n, tx.Commit()
}
