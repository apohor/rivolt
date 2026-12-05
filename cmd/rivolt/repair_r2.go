package main

import (
	"context"
	"database/sql"
	"encoding/csv"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/repair/r2"
	"github.com/apohor/rivolt/internal/rivian"
	"github.com/apohor/rivolt/internal/settings"
)

// runRepairR2History rebuilds a vehicle's drives and charges in a
// window from its vehicle_state rows (internal/repair/r2), for R2s
// recorded before #214 whose drives never closed and whose charges were
// never recorded. Dry run by default; --apply needs --backup (a new
// CSV: every replaced row, then the ids it inserted) and runs in one
// transaction; --restore-csv undoes an apply. Prints no locations.
//
// --split odometer is for an R2 that lost its Parallax stream (power,
// gear and speed blank while odometer, GPS and SoC kept coming): trips
// come from odometer and GPS movement where power is blank, the plan
// only adds drives (stored drives stay, a trip overlapping one is
// dropped), adds no charges, and --apply needs the dry run's
// --expect-sha.
func runRepairR2History(args []string) int {
	fs := flag.NewFlagSet("repair-r2-history", flag.ContinueOnError)
	vehicle := fs.String("vehicle", "", "Rivian vehicle id, e.g. 01-000000001 (required)")
	sinceS := fs.String("since", "", "window start, RFC3339 (required)")
	untilS := fs.String("until", "", "window end, RFC3339, before the fixed release reached prod (required)")
	apply := fs.Bool("apply", false, "write the plan (default: dry run)")
	backup := fs.String("backup", "", "with --apply: new CSV for the backup (required)")
	restoreCSV := fs.String("restore-csv", "", "undo an apply from its --backup CSV (dry run unless --apply)")
	split := fs.String("split", "power", `how trips are found: "power" (power "go"; replaces the window's live drives) or "odometer" (odometer/GPS movement where power is blank; adds drives only)`)
	expectSHA := fs.String("expect-sha", "", "with --split odometer --apply: the dry run's plan sha256 (required)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *vehicle == "" {
		fmt.Fprintln(os.Stderr, "repair-r2-history: --vehicle is required")
		return 2
	}
	if *split != "power" && *split != "odometer" {
		fmt.Fprintln(os.Stderr, `repair-r2-history: --split must be "power" or "odometer"`)
		return 2
	}
	odo := *split == "odometer"
	if !odo && *expectSHA != "" {
		fmt.Fprintln(os.Stderr, "repair-r2-history: --expect-sha is checked only with --split odometer; the power mode doesn't recompute a digest")
		return 2
	}
	if odo && *apply && *restoreCSV == "" && *expectSHA == "" {
		fmt.Fprintln(os.Stderr, "repair-r2-history: --split odometer --apply needs --expect-sha from the dry run")
		return 2
	}
	ctx := context.Background()
	pool, err := openRepair(ctx, "repair-r2-history", *apply, *expectSHA)
	if err != nil {
		fmt.Fprintln(os.Stderr, "repair-r2-history: postgres:", err)
		return 1
	}
	defer pool.Close()
	if err := db.RequireTables(ctx, pool, "vehicles", "vehicle_state", "drives", "charges",
		"drive_recaps", "drive_efficiency", "drive_weather", "drive_weather_series"); err != nil {
		fmt.Fprintln(os.Stderr, "repair-r2-history:", err)
		return 1
	}
	v, err := r2.LoadVehicle(ctx, pool, *vehicle)
	if err != nil {
		fmt.Fprintln(os.Stderr, "repair-r2-history:", err)
		return 1
	}

	if *restoreCSV != "" {
		f, err := os.Open(*restoreCSV)
		if err != nil {
			fmt.Fprintln(os.Stderr, "repair-r2-history:", err)
			return 1
		}
		rows, err := readR2CSV(f)
		_ = f.Close()
		if err != nil {
			fmt.Fprintln(os.Stderr, "repair-r2-history:", err)
			return 1
		}
		fmt.Printf("%s: %d row(s) to put back or remove\n", *restoreCSV, len(rows))
		if !*apply {
			fmt.Println("dry run; pass --apply to restore")
			return 0
		}
		if err := r2.Restore(ctx, pool, v, rows); err != nil {
			fmt.Fprintln(os.Stderr, "repair-r2-history: restore:", err)
			return 1
		}
		fmt.Println("restored")
		return 0
	}

	since, err1 := time.Parse(time.RFC3339, *sinceS)
	until, err2 := time.Parse(time.RFC3339, *untilS)
	if err1 != nil || err2 != nil || !until.After(since) {
		fmt.Fprintln(os.Stderr, "repair-r2-history: --since/--until must be RFC3339, since < until")
		return 2
	}
	if *apply && *backup == "" {
		fmt.Fprintln(os.Stderr, "repair-r2-history: --apply needs --backup FILE")
		return 2
	}
	rows, err := r2.LoadRows(ctx, pool, v, since, until)
	if err != nil {
		fmt.Fprintln(os.Stderr, "repair-r2-history: samples:", err)
		return 1
	}
	drives, err := r2.LoadDrives(ctx, pool, v, since, until)
	if err != nil {
		fmt.Fprintln(os.Stderr, "repair-r2-history: drives:", err)
		return 1
	}
	stored, err := r2.LoadCharges(ctx, pool, v, since, until)
	if err != nil {
		fmt.Fprintln(os.Stderr, "repair-r2-history: charges:", err)
		return 1
	}
	trips, chs := r2.Segment(rows)
	var silences []r2.Silence
	if odo {
		trips, silences = r2.OdometerTrips(rows)
	}
	// AC charges at home get the home rate, as the recorder stamps them;
	// away (or no home/rate) stays unpriced.
	// (The odometer mode adds no charges, so it reads no settings.)
	if !odo {
		ss := settings.NewFactory(pool).For(v.UserID)
		pr := r2.Pricing{HomeRadiusM: rivian.HomeRadiusM, DCFCMinKW: rivian.DCFCMinKW}
		if cfg, err := settings.GetChargingConfig(ctx, ss); err == nil {
			pr.HomeRate, pr.Currency = cfg.HomePricePerKWh, cfg.HomeCurrency
		}
		if h, err := settings.GetHomeLocation(ctx, ss); err == nil && h.Set {
			pr.HomeKnown, pr.HomeLat, pr.HomeLon = true, h.Latitude, h.Longitude
		}
		chs = r2.PriceCharges(chs, pr)
	}
	makePlan := r2.MakePlan
	if odo {
		makePlan = r2.MakeInsertPlan
	}
	plan, err := makePlan(v, since, until, trips, chs, drives, stored)
	if err != nil {
		fmt.Fprintln(os.Stderr, "repair-r2-history: refusing:", err)
		return 1
	}
	printR2Plan(os.Stdout, plan, len(rows))
	if odo {
		plan.RepairTag = "r2-odometer"
		digest := r2.PlanDigest(plan)
		printOdoChecks(os.Stdout, plan, rows, silences, digest)
		if !*apply {
			fmt.Printf("\ndry run: nothing written (pass --apply --expect-sha %s --backup FILE)\n", digest)
			return 0
		}
		if *expectSHA != digest {
			fmt.Fprintf(os.Stderr, "repair-r2-history: NOT applied: plan sha256 %s, --expect-sha %s (the data changed since the dry run)\n", digest, *expectSHA)
			return 1
		}
		return applyR2(ctx, pool, plan, *backup)
	}
	// The window must end before the fixed recorder (#214) reached prod:
	// after that, live drives are right and must not be replaced.
	var newest time.Time
	for _, d := range plan.DeleteDrives {
		if d.End.After(newest) {
			newest = d.End
		}
	}
	fmt.Printf("\nwindow check: newest replaced drive ends %s", fmtTime(newest))
	if next, ok, err := r2.NextLiveDriveAfter(ctx, pool, v, until); err == nil && ok {
		fmt.Printf("; next live drive after --until starts %s", fmtTime(next))
	}
	fmt.Println("\n  --until must be before the release with #214 reached prod; confirm before --apply")
	if !*apply {
		fmt.Println("\ndry run: nothing written (pass --apply --backup FILE)")
		return 0
	}
	return applyR2(ctx, pool, plan, *backup)
}

// applyR2 writes the plan in one transaction, the backup first.
func applyR2(ctx context.Context, pool *sql.DB, plan r2.Plan, backup string) int {
	f, err := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "repair-r2-history: backup:", err)
		return 1
	}
	defer func() { _ = f.Close() }() // error paths; the success path checks the close below
	w := csv.NewWriter(f)
	_ = w.Write([]string{"kind", "row_json"})
	sink := func(rs []r2.BackupRow) error {
		for _, r := range rs {
			if err := w.Write([]string{r.Kind, string(r.Row)}); err != nil {
				return err
			}
		}
		w.Flush()
		if err := w.Error(); err != nil {
			return err
		}
		return f.Sync()
	}
	if err := r2.Apply(ctx, pool, plan, rivian.EncodePolyline, sink); err != nil {
		fmt.Fprintln(os.Stderr, "repair-r2-history: apply (rolled back):", err)
		return 1
	}
	if err := f.Close(); err != nil {
		fmt.Fprintln(os.Stderr, "repair-r2-history: backup: close (the change is applied; check the backup file):", err)
		return 1
	}
	fmt.Printf("applied: %d drive(s) replaced by %d, %d charge(s) added; backup %s (undo: --restore-csv)\n",
		len(plan.DeleteDrives), len(plan.InsertDrives), len(plan.InsertCharges), backup)
	return 0
}

// printOdoChecks prints what an operator checks an odometer plan
// against: the odometer's rise in the window against the new trips,
// the drives kept, and any rise across a telemetry silence.
func printOdoChecks(w io.Writer, p r2.Plan, rows []r2.Row, silences []r2.Silence, digest string) {
	var newMi, keptMi, silentMi float64
	for _, t := range p.InsertDrives {
		newMi += t.DistanceMi()
	}
	fmt.Fprintf(w, "\nkept %d stored drive(s) in the window:\n", len(p.KeptDrives))
	for _, d := range p.KeptDrives {
		// Only a drive wholly inside the window counts against the
		// window's odometer rise.
		edge := ""
		if d.Start.Before(p.Since) || d.End.After(p.Until) {
			edge = "  (crosses the window's edge; not counted below)"
		} else {
			keptMi += d.Miles
		}
		fmt.Fprintf(w, "  %s  %s → %s  %8.1f mi%s\n", d.ExternalID,
			d.Start.UTC().Format("2006-01-02 15:04"), d.End.UTC().Format("2006-01-02 15:04"), d.Miles, edge)
	}
	for _, s := range silences {
		silentMi += s.Miles
		fmt.Fprintf(w, "  not rebuilt: odometer rose %.1f mi across a telemetry gap %s → %s\n", s.Miles,
			s.From.UTC().Format("2006-01-02 15:04"), s.To.UTC().Format("2006-01-02 15:04"))
	}
	fmt.Fprintf(w, "\nodometer check: rise in window %.1f mi; new trips %.1f + kept drives %.1f + silences %.1f = %.1f mi\n",
		r2.OdometerRise(rows), newMi, keptMi, silentMi, newMi+keptMi+silentMi)
	fmt.Fprintf(w, "plan sha256: %s\n", digest)
}

func printR2Plan(w io.Writer, p r2.Plan, nRows int) {
	fmt.Fprintf(w, "%s  %s → %s  (%d samples)\n", p.Vehicle.RivianID,
		p.Since.UTC().Format(time.RFC3339), p.Until.UTC().Format(time.RFC3339), nRows)
	var oldMi float64
	fmt.Fprintf(w, "\nreplace %d drive(s):\n", len(p.DeleteDrives))
	for _, d := range p.DeleteDrives {
		oldMi += d.Miles
		fmt.Fprintf(w, "  %s  %s → %s  %8.1f mi  (%s)\n", d.ExternalID,
			d.Start.UTC().Format("2006-01-02 15:04"), d.End.UTC().Format("2006-01-02 15:04"), d.Miles, d.End.Sub(d.Start).Round(time.Minute))
	}
	var newMi, kwh float64
	fmt.Fprintf(w, "\nwith %d trip(s):\n", len(p.InsertDrives))
	for _, t := range p.InsertDrives {
		newMi += t.DistanceMi()
		end := t.End.UTC().Format("15:04")
		if t.End.UTC().YearDay() != t.Start.UTC().YearDay() {
			end = t.End.UTC().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(w, "  %s → %s  %6.1f mi  %5.1f kWh  max %3.0f mph\n",
			t.Start.UTC().Format("2006-01-02 15:04"), end, t.DistanceMi(), t.EnergyKWh(p.Vehicle.PackKWh), t.MaxSpeedMph)
	}
	fmt.Fprintf(w, "\nadd %d charge(s):\n", len(p.InsertCharges))
	for _, c := range p.InsertCharges {
		kwh += c.EnergyKWh
		price := "unpriced"
		if c.CostSource != "" {
			price = fmt.Sprintf("$%.2f %s @ %.3f/kWh", c.Cost, c.CostSource, c.PricePerKWh)
		}
		fmt.Fprintf(w, "  %s → %s  %5.1f kWh  peak %4.1f kW  SoC %.0f→%.0f%%  place %-4s  %s\n",
			c.Start.UTC().Format("2006-01-02 15:04"), c.End.UTC().Format("15:04"), c.EnergyKWh, c.PeakKW, c.StartSoC, c.EndSoC, c.Place, price)
	}
	for _, s := range p.Skipped {
		fmt.Fprintf(w, "  skipped: %s\n", s)
	}
	for _, s := range p.Notes {
		fmt.Fprintf(w, "  note: %s\n", s)
	}
	fmt.Fprintf(w, "\ntotals: drives %d → %d (%.1f → %.1f mi), charges +%d (%.1f kWh)\n",
		len(p.DeleteDrives), len(p.InsertDrives), oldMi, newMi, len(p.InsertCharges), kwh)
}

func readR2CSV(r io.Reader) ([]r2.BackupRow, error) {
	recs, err := csv.NewReader(r).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(recs) == 0 || len(recs[0]) != 2 || recs[0][0] != "kind" {
		return nil, fmt.Errorf("not a repair-r2-history backup")
	}
	out := make([]r2.BackupRow, 0, len(recs)-1)
	for i, rec := range recs[1:] {
		if len(rec) != 2 || rec[0] == "" {
			return nil, fmt.Errorf("line %d: malformed", i+2)
		}
		out = append(out, r2.BackupRow{Kind: rec[0], Row: []byte(rec[1])})
	}
	return out, nil
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}
