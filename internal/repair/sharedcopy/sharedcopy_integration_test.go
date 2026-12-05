//go:build integration

package sharedcopy

import (
	"context"
	"database/sql"
	"io"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/repair/operator"
	"github.com/apohor/rivolt/internal/testpg"
)

const repairPassword = "sharedcopy-test-pw"

// Against real Postgres, run as the repair role through the audited operator path: two accounts hold one truck; account A recorded
// a gap, account B did not. The plan copies A's closed rows that started in the gap after B's vehicle row existed; each copy is B's
// own (B's place and price, A's recorder energy and not its receipt's, none of A's notes, tags or repair markers); a stale approval
// is refused; the undo removes exactly the batch and refuses rows B changed since.
func TestCopyGapToTheOtherAccount(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	dsn := testpg.DSN(ctx, t)
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	repairDSN := repairRole(ctx, t, pool, dsn)
	repair := func(digest string) (*sql.DB, func()) {
		getenv := func(k string) string {
			return map[string]string{operator.EnvDSN: repairDSN, operator.EnvRole: "lead", operator.EnvReason: "test", operator.EnvDigest: digest}[k]
		}
		run, err := operator.Open(ctx, "repair-shared-vehicle-copy", true, digest, getenv, "unused", io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		return run.Pool, func() { _ = run.Done(nil); _ = run.Pool.Close() }
	}

	ua, _ := db.EnsureUser(ctx, pool, "sc-a")
	ub, _ := db.EnsureUser(ctx, pool, "sc-b")
	uc, _ := db.EnsureUser(ctx, pool, "sc-c")
	since := time.Now().UTC().Add(-72 * time.Hour).Truncate(time.Hour)
	until := since.Add(48 * time.Hour)
	mkVeh := func(uid uuid.UUID, rid string, created time.Time) uuid.UUID {
		var id uuid.UUID
		if err := pool.QueryRowContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model, pack_kwh, created_at) VALUES ($1,$2,'R1T',100,$3) RETURNING id`,
			uid, rid, created).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// B added the truck 30 minutes into the window: what A recorded before that is not B's.
	va, vb, vc := mkVeh(ua, "sc-shared", since.Add(-24*time.Hour)), mkVeh(ub, "sc-shared", since.Add(30*time.Minute)), mkVeh(uc, "sc-other", since)

	drive := func(uid, vid uuid.UUID, ext string, start time.Time, mins int, meta string) uuid.UUID {
		var id uuid.UUID
		if err := pool.QueryRowContext(ctx, `
			INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, distance_mi, source, notes, tags, metadata)
			VALUES ($1,$2,$3,$4,$5,12,'live','a note',ARRAY['work'],$6::jsonb) RETURNING id`, uid, vid, ext, start, start.Add(time.Duration(mins)*time.Minute), meta).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	charge := func(uid, vid uuid.UUID, ext string, start time.Time, kw float64, costSource, state string, cost float64, meta string) uuid.UUID {
		var id uuid.UUID
		if err := pool.QueryRowContext(ctx, `
			INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, start_soc_pct, end_soc_pct, energy_added_kwh, avg_power_kw,
			                     max_power_kw, active_seconds, source, final_state, cost, price_per_kwh, currency, cost_source, notes, tags,
			                     lat, lon, place, network, network_state, metadata)
			VALUES ($1,$2,$3,$4,$5,20,60,40,20,$6::float8,$7,'live',$8,$9::numeric,$9::numeric/40,'USD',$10::text,'mine',ARRAY['x'],30.0,-97.0,'home',
			        CASE WHEN $6::float8 > 50 THEN 'tesla' END, CASE WHEN $6::float8 > 50 THEN 'confirmed' END, $11::jsonb) RETURNING id`,
			uid, vid, ext, start, start.Add(2*time.Hour), kw, 7200.0, state, cost, costSource, meta).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	drive(ua, va, "d-before-b", since.Add(10*time.Minute), 10, `{}`)
	d1 := drive(ua, va, "d1", since.Add(time.Hour), 30, `{"stretched_repair":{"batch":"x"},"keep":1}`)
	drive(ua, va, "d2", since.Add(5*time.Hour), 30, `{}`)
	drive(ua, va, "d-open", since.Add(9*time.Hour), 30, `{"open":true}`)
	drive(ua, va, "d-overlap", since.Add(20*time.Hour), 30, `{}`)
	drive(ub, vb, "b-own", since.Add(20*time.Hour+10*time.Minute), 30, `{}`)
	drive(uc, vc, "c1", since.Add(time.Hour), 30, `{}`)
	// A home charge whose energy and cost A's receipt corrected (the recorder had 35 kWh), a fast one at A's network price, one open.
	charge(ua, va, "c-home", since.Add(2*time.Hour), 7, "home_rate", "charging_complete", 8,
		`{"energy_source":"rivian_receipt","energy_recorded_kwh":35,"avg_power_recorded_kw":17.5,"cost_recorded":7,"cost_applied":8}`)
	charge(ua, va, "c-fast", since.Add(6*time.Hour), 150, "network_estimate", "charging_complete", 20, `{}`)
	charge(ua, va, "c-open", since.Add(30*time.Hour), 7, "home_rate", "charging_active", 1, `{}`)

	src, dst, err := LoadPair(ctx, pool, va, vb)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadPair(ctx, pool, va, vc); err == nil {
		t.Fatal("a pair of two different trucks was accepted")
	}
	if _, _, err := LoadPair(ctx, pool, va, va); err == nil {
		t.Fatal("the same vehicle row twice was accepted")
	}
	// B's account: everything is away from its home; slow charging gets its 0.10, a fast charge stays unpriced.
	acct := Account{
		Place: func(lat, lon float64) string { return "away" },
		Price: func(c *Charge) {
			if c.MaxPowerKW > 50 {
				return
			}
			c.Cost, c.PricePerKWh, c.Currency, c.NewCostSource = 0.10*c.EnergyKWh, 0.10, "USD", "home_rate"
		},
	}
	p, err := MakePlan(ctx, pool, src, dst, since, until, acct)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Drives) != 2 || len(p.Charges) != 2 {
		t.Fatalf("plan: %d drives, %d charges (skipped %v); want 2 and 2", len(p.Drives), len(p.Charges), p.Skipped)
	}
	for k, want := range map[string]int{"drive: started before the target's vehicle row existed": 1, "drive: still open": 1,
		"drive: overlaps a drive the target has": 1, "charge: still open": 1} {
		if p.Skipped[k] != want {
			t.Errorf("skipped %q = %d, want %d (all: %v)", k, p.Skipped[k], want, p.Skipped)
		}
	}
	if !p.From.Equal(dst.CreatedAt.UTC()) {
		t.Errorf("plan starts at %v, want the target row's creation %v", p.From, dst.CreatedAt)
	}
	sha := p.Digest()

	// A source row that changes after the approved dry run changes the digest: the apply refuses it, and nothing is written.
	if _, err := pool.ExecContext(ctx, `UPDATE drives SET metadata = metadata || '{"touched":1}' WHERE id = $1`, d1); err != nil {
		t.Fatal(err)
	}
	rp, done := repair(sha)
	if _, err := Apply(ctx, rp, src, dst, since, until, acct, uuid.New(), p.Count(), sha, nil); err == nil {
		t.Fatal("applied a plan whose source row changed since the dry run")
	}
	done()
	p, _ = MakePlan(ctx, pool, src, dst, since, until, acct)
	sha = p.Digest()

	apply := func() uuid.UUID {
		t.Helper()
		batch := uuid.New()
		rp, done := repair(sha)
		defer done()
		var got []Inserted
		n, err := Apply(ctx, rp, src, dst, since, until, acct, batch, p.Count(), sha, func(r []Inserted) error { got = r; return nil })
		if err != nil || n != 4 || len(got) != 4 {
			t.Fatalf("apply: %d, %v (sink got %d)", n, err, len(got))
		}
		return batch
	}
	batch := apply()

	// B's copies are B's own.
	var notes, tags, wrongUser, marked, foreign int
	if err := pool.QueryRowContext(ctx, `
		SELECT count(*) FILTER (WHERE notes IS NOT NULL), count(*) FILTER (WHERE tags <> '{}'), count(*) FILTER (WHERE user_id <> $2),
		       count(*) FILTER (WHERE metadata->'shared_backfill'->>'from' = $3),
		       count(*) FILTER (WHERE metadata ?| ARRAY['stretched_repair','energy_source','energy_recorded_kwh','cost_applied','open'])
		  FROM (SELECT notes, tags, user_id, metadata FROM drives WHERE vehicle_id = $1 AND external_id <> 'b-own'
		        UNION ALL SELECT notes, tags, user_id, metadata FROM charges WHERE vehicle_id = $1) x`, vb, ub, va.String()).Scan(&notes, &tags, &wrongUser, &marked, &foreign); err != nil {
		t.Fatal(err)
	}
	if notes+tags+wrongUser+foreign != 0 || marked != 4 {
		t.Errorf("copies: %d with notes, %d with tags, %d under another account, %d with A's receipt or repair keys, %d marked (want 0,0,0,0,4)",
			notes, tags, wrongUser, foreign, marked)
	}
	var keep int
	_ = pool.QueryRowContext(ctx, `SELECT count(*) FROM drives WHERE vehicle_id = $1 AND external_id = 'd1' AND metadata->>'keep' = '1'`, vb).Scan(&keep)
	if keep != 1 {
		t.Error("the recorder's own metadata was not copied")
	}
	var homeKWh, homeAvg float64
	var homeCost, homeSrc, homePlace string
	var fastCost, fastSrc, fastNet, fastState sql.NullString
	if err := pool.QueryRowContext(ctx, `
		SELECT h.energy_added_kwh, h.avg_power_kw, h.cost::text, h.cost_source, h.place, f.cost::text, f.cost_source, f.network, f.network_state
		  FROM charges h, charges f
		 WHERE h.vehicle_id = $1 AND h.external_id = 'c-home' AND f.vehicle_id = $1 AND f.external_id = 'c-fast'`, vb).Scan(
		&homeKWh, &homeAvg, &homeCost, &homeSrc, &homePlace, &fastCost, &fastSrc, &fastNet, &fastState); err != nil {
		t.Fatal(err)
	}
	if homeKWh != 35 || homeAvg != 17.5 || homeCost != "3.5000" || homeSrc != "home_rate" || homePlace != "away" {
		t.Errorf("home charge for B: %v kWh avg %v, cost %s (%s), place %s; want the recorder's 35 kWh at B's rate (3.5000 home_rate), B's place away",
			homeKWh, homeAvg, homeCost, homeSrc, homePlace)
	}
	if fastCost.Valid || fastSrc.Valid || fastNet.Valid || fastState.Valid {
		t.Errorf("fast charge for B: cost %v (%v) network %v %v; want unpriced: A's network price and confirmation are A's", fastCost, fastSrc, fastNet, fastState)
	}
	// A's own rows are untouched.
	var aRows int
	_ = pool.QueryRowContext(ctx, `SELECT count(*) FROM drives WHERE vehicle_id = $1 AND metadata ? 'shared_backfill'`, va).Scan(&aRows)
	if aRows != 0 {
		t.Error("the source rows were marked")
	}
	// A second run plans nothing new.
	if p2, err := MakePlan(ctx, pool, src, dst, since, until, acct); err != nil || p2.Count() != 0 {
		t.Fatalf("re-plan after apply: %v rows (%v), want 0", p2, err)
	}

	// Undo of an untouched batch: exactly its rows.
	u, err := MakeUndoPlan(ctx, pool, vb, batch, false)
	if err != nil || len(u.Drives) != 2 || len(u.Charges) != 2 || len(u.Blocked) != 0 {
		t.Fatalf("undo plan %+v (%v)", u, err)
	}
	rp, done = repair(u.Digest(vb, batch))
	if n, err := Undo(ctx, rp, vb, batch, u.Digest(vb, batch)); err != nil || n != 4 {
		t.Fatalf("undo: %d, %v", n, err)
	}
	done()
	var left int
	_ = pool.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM drives WHERE vehicle_id = $1) + (SELECT count(*) FROM charges WHERE vehicle_id = $1)`, vb).Scan(&left)
	if left != 1 {
		t.Errorf("%d rows on B after undo, want B's own drive only", left)
	}

	// Copied again, then B edits a copy: the undo leaves the batch alone, B's edit included.
	batch = apply()
	if _, err := pool.ExecContext(ctx, `UPDATE charges SET notes = 'B paid 5' WHERE vehicle_id = $1 AND external_id = 'c-fast'`, vb); err != nil {
		t.Fatal(err)
	}
	u, _ = MakeUndoPlan(ctx, pool, vb, batch, false)
	if u.Blocked["charge: changed since the copy"] != 1 {
		t.Fatalf("undo plan after B's edit: blocked %v", u.Blocked)
	}
	rp, done = repair(u.Digest(vb, batch))
	defer done()
	if _, err := Undo(ctx, rp, vb, batch, u.Digest(vb, batch)); err == nil {
		t.Fatal("undo deleted a batch with a row B changed")
	}
	_ = pool.QueryRowContext(ctx, `SELECT count(*) FROM charges WHERE vehicle_id = $1 AND notes = 'B paid 5'`, vb).Scan(&left)
	if left != 1 {
		t.Error("B's edited charge is gone")
	}
}

// repairRole creates and grants the repair role (cluster-wide: an earlier test may have made it) and returns its DSN.
func repairRole(ctx context.Context, t *testing.T, owner *sql.DB, dsn string) string {
	t.Helper()
	var have bool
	if err := owner.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'rivolt_repair')`).Scan(&have); err != nil {
		t.Fatal(err)
	}
	if !have {
		if _, err := owner.ExecContext(ctx, `CREATE ROLE rivolt_repair LOGIN BYPASSRLS PASSWORD '`+repairPassword+`'`); err != nil {
			t.Fatal(err)
		}
	} else if _, err := owner.ExecContext(ctx, `ALTER ROLE rivolt_repair PASSWORD '`+repairPassword+`'`); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.GrantRepair(ctx, owner); err != nil || !ok {
		t.Fatalf("grants: ok=%v err=%v", ok, err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("rivolt_repair", repairPassword)
	return u.String()
}
