package main

import (
	"context"
	"encoding/csv"
	"flag"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/repair/sharedcopy"
	"github.com/apohor/rivolt/internal/rivian"
	"github.com/apohor/rivolt/internal/settings"
)

// runRepairSharedCopy backfills a shared vehicle's gap (internal/repair/sharedcopy): the drives and charges vehicle row --from
// recorded in [--since, --until) while vehicle row --to, the same Rivian vehicle under another account, recorded nothing. Each copy
// is the --to account's own row: its place, its home rate where the source was priced by its account, none of the source account's
// notes, tags, overrides, locations or receipts. Dry run unless --apply; the dry run prints counts and the sha256. --apply needs the
// approved dry run's --expect-count and --expect-sha and a --backup CSV path, and inserts in one transaction. Undo with --undo BATCH.
func runRepairSharedCopy(args []string) int {
	const tool = "repair-shared-vehicle-copy"
	fs := flag.NewFlagSet(tool, flag.ContinueOnError)
	from := fs.String("from", "", "source vehicle row id (the account that recorded)")
	to := fs.String("to", "", "target vehicle row id (the account that did not)")
	since := fs.String("since", "", "gap start, RFC 3339 (rows that started at or after it)")
	until := fs.String("until", "", "gap end, RFC 3339 (rows that started and ended before it)")
	apply := fs.Bool("apply", false, "insert the rows (default: dry run)")
	expectCount := fs.Int("expect-count", -1, "with --apply: the approved dry run's row count (required)")
	expectSHA := fs.String("expect-sha", "", "with --apply: the approved dry run's sha256 (required)")
	backup := fs.String("backup", "", "with --apply: CSV of the inserted row ids (required; must not exist)")
	undo := fs.String("undo", "", "delete a batch's rows from --to (dry run unless --apply)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dstID, err := uuid.Parse(*to)
	if err != nil {
		fmt.Fprintln(os.Stderr, tool+": --to needs a vehicle row uuid")
		return 2
	}
	ctx := context.Background()
	if *undo != "" {
		return runSharedCopyUndo(ctx, tool, dstID, *undo, *apply, *expectSHA)
	}
	srcID, err := uuid.Parse(*from)
	if err != nil {
		fmt.Fprintln(os.Stderr, tool+": --from needs a vehicle row uuid")
		return 2
	}
	t0, err1 := time.Parse(time.RFC3339, *since)
	t1, err2 := time.Parse(time.RFC3339, *until)
	if err1 != nil || err2 != nil {
		fmt.Fprintln(os.Stderr, tool+": --since and --until need RFC 3339 times")
		return 2
	}
	if *apply && (*expectCount < 0 || *expectSHA == "" || *backup == "") {
		fmt.Fprintln(os.Stderr, tool+": --apply requires --expect-count, --expect-sha and --backup")
		return 2
	}
	pool, err := openRepair(ctx, tool, *apply, *expectSHA)
	if err != nil {
		fmt.Fprintln(os.Stderr, tool+": postgres:", err)
		return 1
	}
	defer pool.Close()
	// Never migrate: a newer binary must not change prod's schema.
	if err := db.RequireTables(ctx, pool, "vehicles", "drives", "charges", "user_settings"); err != nil {
		fmt.Fprintln(os.Stderr, tool+":", err)
		return 1
	}
	src, dst, err := sharedcopy.LoadPair(ctx, pool, srcID, dstID)
	if err != nil {
		fmt.Fprintln(os.Stderr, tool+":", err)
		return 1
	}
	acct, err := sharedCopyAccount(ctx, settings.NewFactory(pool).For(dst.UserID))
	if err != nil {
		fmt.Fprintln(os.Stderr, tool+": the target account's settings:", err)
		return 1
	}

	if !*apply {
		plan, err := sharedcopy.MakePlan(ctx, pool, src, dst, t0, t1, acct)
		if err != nil {
			fmt.Fprintln(os.Stderr, tool+":", err)
			return 1
		}
		printSharedCopyPlan(plan)
		fmt.Println("dry run; nothing written. Apply with --apply --expect-count N --expect-sha SHA --backup CSV.")
		return 0
	}
	f, err := os.OpenFile(*backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, tool+": backup:", err)
		return 1
	}
	defer func() { _ = f.Close() }()
	w := csv.NewWriter(f)
	batch := uuid.New()
	fmt.Printf("backup file: %s (batch %s)\n", *backup, batch)
	n, err := sharedcopy.Apply(ctx, pool, src, dst, t0, t1, acct, batch, *expectCount, *expectSHA, func(rows []sharedcopy.Inserted) error {
		_ = w.Write([]string{"batch_id", "kind", "new_id", "source_id"})
		for _, r := range rows {
			_ = w.Write([]string{batch.String(), r.Kind, r.ID.String(), r.SourceID.String()})
		}
		w.Flush()
		if err := w.Error(); err != nil {
			return err
		}
		return f.Sync()
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, tool+": NOT applied:", err)
		return 1
	}
	if err := f.Close(); err != nil {
		fmt.Fprintln(os.Stderr, tool+": backup close:", err)
		return 1
	}
	fmt.Printf("inserted %d row(s) on vehicle row %s in one transaction (batch %s); undo: --to %s --undo %s\n", n, dst.ID.String()[:8], batch,
		dst.ID, batch)
	return 0
}

// sharedCopyAccount prices and places charges as the target account's recorder would, from its settings read once (an error stops
// the run: a guessed home or rate would misplace or misprice every row). Home or away against its saved home (none saved: no place).
// Slow charging not away from home gets its home rate; a fast charge or AC away is left unpriced for the account to price, since its
// network rates and memberships are its own (the recorder's network pricing needs the live detector, not run here).
func sharedCopyAccount(ctx context.Context, ss *settings.Store) (sharedcopy.Account, error) {
	h, err := settings.GetHomeLocation(ctx, ss)
	if err != nil {
		return sharedcopy.Account{}, fmt.Errorf("home location: %w", err)
	}
	cfg, err := settings.GetChargingConfig(ctx, ss)
	if err != nil {
		return sharedcopy.Account{}, fmt.Errorf("charging config: %w", err)
	}
	home := rivian.HomeLookup(func() (float64, float64, bool) { return h.Latitude, h.Longitude, h.Set })
	return sharedcopy.Account{
		Place: func(lat, lon float64) string { return rivian.PlaceOf(lat, lon, home) },
		Price: func(c *sharedcopy.Charge) {
			if rivian.IsDCFCSession(c.MaxPowerKW, c.EnergyKWh, c.ActiveSeconds, c.EndedAt.Sub(c.StartedAt)) || c.Place == rivian.PlaceAway {
				return
			}
			if cfg.HomePricePerKWh <= 0 {
				return
			}
			c.PricePerKWh, c.Currency = cfg.HomePricePerKWh, cfg.HomeCurrency
			c.Cost = cfg.HomePricePerKWh * c.EnergyKWh
			c.NewCostSource = rivian.CostSourceHomeRate
		},
	}, nil
}

// printSharedCopyPlan prints counts and ids only (uuid prefixes), never positions or names.
func printSharedCopyPlan(p *sharedcopy.Plan) {
	fmt.Printf("from vehicle row %s to vehicle row %s, rows started in [%s, %s)\n", p.Src.ID.String()[:8], p.Dst.ID.String()[:8],
		p.Since.Format(time.RFC3339), p.Until.Format(time.RFC3339))
	if p.From.After(p.Since) {
		fmt.Printf("the target's vehicle row was created at %s: rows that started before it are not copied\n", p.From.Format(time.RFC3339))
	}
	var mi float64
	for _, d := range p.Drives {
		mi += d.DistanceMi
	}
	fmt.Printf("drives to copy: %d (%.1f mi)\n", len(p.Drives), mi)
	byCost := map[string]int{}
	var kwh float64
	for _, c := range p.Charges {
		kwh += c.EnergyKWh
		k := "kept " + c.CostSource
		if c.Reprice {
			k = c.CostSource + " -> " + c.NewCostSource
			if c.NewCostSource == "" {
				k = c.CostSource + " -> unpriced"
			}
		}
		byCost[k]++
	}
	fmt.Printf("charges to copy: %d (%.1f kWh)\n", len(p.Charges), kwh)
	var keys []string
	for k := range byCost {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("  price %s: %d\n", k, byCost[k])
	}
	keys = keys[:0]
	for k := range p.Skipped {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("skipped (%s): %d\n", k, p.Skipped[k])
	}
	fmt.Printf("rows to insert: %d\n", p.Count())
	fmt.Printf("sha256: %s\n", p.Digest())
}

// runSharedCopyUndo deletes a batch from the target vehicle row. The dry run prints the counts and the digest the apply needs.
func runSharedCopyUndo(ctx context.Context, tool string, dst uuid.UUID, batchArg string, apply bool, expectSHA string) int {
	batch, err := uuid.Parse(batchArg)
	if err != nil {
		fmt.Fprintln(os.Stderr, tool+": --undo needs a batch uuid")
		return 2
	}
	pool, err := openRepair(ctx, tool, apply, expectSHA)
	if err != nil {
		fmt.Fprintln(os.Stderr, tool+": postgres:", err)
		return 1
	}
	defer pool.Close()
	u, err := sharedcopy.MakeUndoPlan(ctx, pool, dst, batch, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, tool+":", err)
		return 1
	}
	digest := u.Digest(dst, batch)
	fmt.Printf("batch %s on vehicle row %s: %d drive(s), %d charge(s) to delete\n", batch, dst.String()[:8], len(u.Drives), len(u.Charges))
	keys := make([]string, 0, len(u.Blocked))
	for k := range u.Blocked {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("  blocked (%s): %d\n", k, u.Blocked[k])
	}
	fmt.Printf("sha256: %s\n", digest)
	if !apply {
		fmt.Println("dry run; nothing deleted. Apply with --apply --expect-sha SHA (refused while any row is blocked).")
		return 0
	}
	n, err := sharedcopy.Undo(ctx, pool, dst, batch, expectSHA)
	if err != nil {
		fmt.Fprintln(os.Stderr, tool+": NOT applied:", err)
		return 1
	}
	fmt.Printf("deleted %d row(s)\n", n)
	return 0
}
