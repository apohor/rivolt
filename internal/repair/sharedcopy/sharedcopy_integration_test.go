//go:build integration

package sharedcopy

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/testpg"
)

// Against real Postgres: two accounts hold one truck; account A recorded a gap, account B did not. The plan copies A's closed rows that
// started in the gap and nothing else; each copy is B's own (B's place, B's home rate where A priced it, none of A's notes or tags);
// a stale approval is refused; the undo removes exactly the batch.
func TestCopyGapToTheOtherAccount(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, testpg.DSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	ua, _ := db.EnsureUser(ctx, pool, "sc-a")
	ub, _ := db.EnsureUser(ctx, pool, "sc-b")
	uc, _ := db.EnsureUser(ctx, pool, "sc-c")
	mkVeh := func(uid uuid.UUID, rid string) uuid.UUID {
		var id uuid.UUID
		if err := pool.QueryRowContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model, pack_kwh) VALUES ($1,$2,'R1T',100) RETURNING id`, uid, rid).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	va, vb, vc := mkVeh(ua, "sc-shared"), mkVeh(ub, "sc-shared"), mkVeh(uc, "sc-other")

	since := time.Now().UTC().Add(-72 * time.Hour).Truncate(time.Hour)
	until := since.Add(48 * time.Hour)
	drive := func(uid, vid uuid.UUID, ext string, start time.Time, mins int, meta string) {
		if _, err := pool.ExecContext(ctx, `
			INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, distance_mi, source, notes, tags, metadata)
			VALUES ($1,$2,$3,$4,$5,12,'live','a note',ARRAY['work'],$6::jsonb)`, uid, vid, ext, start, start.Add(time.Duration(mins)*time.Minute), meta); err != nil {
			t.Fatal(err)
		}
	}
	charge := func(uid, vid uuid.UUID, ext string, start time.Time, kw float64, costSource, state string, cost float64) {
		if _, err := pool.ExecContext(ctx, `
			INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, start_soc_pct, end_soc_pct, energy_added_kwh,
			                     max_power_kw, active_seconds, source, final_state, cost, price_per_kwh, currency, cost_source, notes, tags,
			                     lat, lon, place, network, network_state, receipt_cost)
			VALUES ($1,$2,$3,$4,$5,20,60,40,$6::float8,$7,'live',$8,$9::numeric,$9::numeric/40,'USD',$10::text,'mine',ARRAY['x'],30.0,-97.0,'home',
			        CASE WHEN $6::float8 > 50 THEN 'tesla' END, CASE WHEN $6::float8 > 50 THEN 'confirmed' END, CASE WHEN $10::text = 'rivian' THEN $9::numeric END)`,
			uid, vid, ext, start, start.Add(2*time.Hour), kw, 7200.0, state, cost, costSource); err != nil {
			t.Fatal(err)
		}
	}
	// A's rows: before the gap, two drives in it, one still open, one overlapping B's own drive; charges at home (A's home rate), a fast
	// one at a network price, one still charging.
	drive(ua, va, "d-before", since.Add(-time.Hour), 20, `{}`)
	drive(ua, va, "d1", since.Add(time.Hour), 30, `{"src":"x"}`)
	drive(ua, va, "d2", since.Add(5*time.Hour), 30, `{}`)
	drive(ua, va, "d-open", since.Add(9*time.Hour), 30, `{"open":true}`)
	drive(ua, va, "d-overlap", since.Add(20*time.Hour), 30, `{}`)
	drive(ub, vb, "b-own", since.Add(20*time.Hour+10*time.Minute), 30, `{}`)
	drive(uc, vc, "c1", since.Add(time.Hour), 30, `{}`)
	charge(ua, va, "c-home", since.Add(2*time.Hour), 7, "home_rate", "charging_complete", 8)
	charge(ua, va, "c-fast", since.Add(6*time.Hour), 150, "network_estimate", "charging_complete", 20)
	charge(ua, va, "c-open", since.Add(30*time.Hour), 7, "home_rate", "charging_active", 1)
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
	acct := Account{
		Place: func(lat, lon float64) string { return "away" },
		Price: func(c *Charge) {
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
	if p.Skipped["drive: still open"] != 1 || p.Skipped["drive: overlaps a drive the target has"] != 1 || p.Skipped["charge: still open"] != 1 {
		t.Errorf("skipped %v", p.Skipped)
	}
	sha := p.Digest()

	// A stale approval is refused, and nothing is written.
	batch := uuid.New()
	if _, err := Apply(ctx, pool, src, dst, since, until, acct, batch, p.Count(), "00", nil); err == nil {
		t.Fatal("applied with a digest that does not match")
	}
	var got []Inserted
	n, err := Apply(ctx, pool, src, dst, since, until, acct, batch, p.Count(), sha, func(r []Inserted) error { got = r; return nil })
	if err != nil || n != 4 || len(got) != 4 {
		t.Fatalf("apply: %d, %v (sink got %d)", n, err, len(got))
	}

	// B's copies are B's own.
	var notes, tags, wrongUser, srcMarked int
	if err := pool.QueryRowContext(ctx, `
		SELECT count(*) FILTER (WHERE notes IS NOT NULL), count(*) FILTER (WHERE tags <> '{}'), count(*) FILTER (WHERE user_id <> $2),
		       count(*) FILTER (WHERE metadata->'shared_backfill'->>'from' = $3)
		  FROM (SELECT notes, tags, user_id, metadata FROM drives WHERE vehicle_id = $1 AND external_id <> 'b-own'
		        UNION ALL SELECT notes, tags, user_id, metadata FROM charges WHERE vehicle_id = $1) x`, vb, ub, va.String()).Scan(&notes, &tags, &wrongUser, &srcMarked); err != nil {
		t.Fatal(err)
	}
	if notes+tags+wrongUser != 0 || srcMarked != 4 {
		t.Errorf("copies: %d with notes, %d with tags, %d under another account, %d marked (want 0,0,0,4)", notes, tags, wrongUser, srcMarked)
	}
	var homeCost, homeSrc, homePlace, fastCost, fastSrc, fastState, receipt string
	if err := pool.QueryRowContext(ctx, `
		SELECT h.cost::text, h.cost_source, h.place, f.cost::text, f.cost_source, f.network_state, COALESCE(h.receipt_cost::text, '-')
		  FROM charges h, charges f
		 WHERE h.vehicle_id = $1 AND h.external_id = 'c-home' AND f.vehicle_id = $1 AND f.external_id = 'c-fast'`, vb).Scan(
		&homeCost, &homeSrc, &homePlace, &fastCost, &fastSrc, &fastState, &receipt); err != nil {
		t.Fatal(err)
	}
	if homeCost != "4.0000" || homeSrc != "home_rate" || homePlace != "away" {
		t.Errorf("home charge for B: cost %s (%s), place %s; want B's rate 4.0000 home_rate, B's place away", homeCost, homeSrc, homePlace)
	}
	if fastCost != "20.0000" || fastSrc != "network_estimate" || fastState != "estimated" {
		t.Errorf("fast charge for B: cost %s (%s), network %s; want the charger's price kept, A's confirmation not", fastCost, fastSrc, fastState)
	}
	if receipt != "-" {
		t.Error("A's receipt was copied")
	}
	// A's own rows and the other truck are untouched.
	var aRows int
	_ = pool.QueryRowContext(ctx, `SELECT count(*) FROM drives WHERE vehicle_id = $1 AND metadata ? 'shared_backfill'`, va).Scan(&aRows)
	if aRows != 0 {
		t.Error("the source rows were marked")
	}

	// A second run plans nothing new.
	p2, err := MakePlan(ctx, pool, src, dst, since, until, acct)
	if err != nil || p2.Count() != 0 {
		t.Fatalf("re-plan after apply: %d rows (%v), want 0", p2.Count(), err)
	}

	// Undo removes exactly the batch.
	d, c, err := UndoCount(ctx, pool, vb, batch)
	if err != nil || d != 2 || c != 2 {
		t.Fatalf("undo count %d drives %d charges (%v)", d, c, err)
	}
	if n, err := Undo(ctx, pool, vb, batch); err != nil || n != 4 {
		t.Fatalf("undo: %d, %v", n, err)
	}
	var left int
	_ = pool.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM drives WHERE vehicle_id = $1) + (SELECT count(*) FROM charges WHERE vehicle_id = $1)`, vb).Scan(&left)
	if left != 1 {
		t.Errorf("%d rows on B after undo, want B's own drive only", left)
	}
}
