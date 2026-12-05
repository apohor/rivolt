package r2

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// Odometer mode: an R2 that lost its Parallax stream (power_state, gear
// and speed all come over Parallax) keeps sending odometer, GPS and SoC
// about every minute while it moves and every five or six minutes while
// it is parked awake, but power is blank, so no drive opens. Trips are
// rebuilt from movement instead: a row whose power is reported still
// follows power ("go" drives, anything else stops, as in Segment); a row
// with blank power moved when the odometer rose since the row before, or
// when the GPS fix moved more than GPSMoveM.
const (
	// OdoBreak: the odometer and GPS standing still for this long ends a
	// trip. The odometer counts whole kilometres (0.62 mi steps), so a
	// slow stretch or a red light can show no rise for a few minutes;
	// the history importer's run gap is the same 10 minutes.
	OdoBreak = 10 * time.Minute
	// GPSMoveM: a fix this far from the row before is movement. Parked
	// fixes wander well under this.
	GPSMoveM = 150.0
	// MaxRowGap: rows this far apart have lost their telemetry in
	// between (the recorder's liveDriveMaxGap). An odometer rise across
	// such a silence has no times to give a trip; it is reported, not
	// rebuilt.
	MaxRowGap = 30 * time.Minute
)

// Silence is an odometer rise across a telemetry gap of MaxRowGap or
// more: the miles are real, but there is no time to put a trip at.
type Silence struct {
	From, To time.Time
	Miles    float64
}

// OdometerTrips segments rows by movement. See the const block above.
func OdometerTrips(rows []Row) ([]Trip, []Silence) {
	var out []Trip
	var silences []Silence
	var cur *Trip
	var lastMove time.Time
	powerStop := false   // a reported non-go power since the last movement
	drivingGear := false // the current trip has moved in D, R or N
	flush := func() {
		if cur != nil && cur.DistanceMi() >= TripMinMi {
			out = append(out, *cur)
		}
		cur = nil
		powerStop = false
		drivingGear = false
	}
	addPoint := func(r Row) {
		if r.Lat == 0 && r.Lon == 0 {
			return
		}
		if cur.StartLat == 0 && cur.StartLon == 0 {
			cur.StartLat, cur.StartLon = r.Lat, r.Lon
		}
		cur.EndLat, cur.EndLon = r.Lat, r.Lon
		if n := len(cur.Path); n == 0 || cur.Path[n-1] != [2]float64{r.Lat, r.Lon} {
			cur.Path = append(cur.Path, [2]float64{r.Lat, r.Lon})
		}
	}
	lastOdo := 0.0 // the latest real odometer reading (a row may leave it blank)
	for i := range rows {
		r := rows[i]
		var prev *Row
		if i > 0 {
			prev = &rows[i-1]
		}
		odoRose := lastOdo > 0 && r.OdoMi > lastOdo
		before := lastOdo
		if r.OdoMi > 0 {
			lastOdo = r.OdoMi
		}
		gap := time.Duration(0)
		if prev != nil {
			gap = r.At.Sub(prev.At)
		}
		if gap >= MaxRowGap {
			// Telemetry was lost: whatever came before is over, and a
			// rise across the silence can't be placed in time.
			flush()
			if odoRose {
				silences = append(silences, Silence{From: prev.At, To: r.At, Miles: r.OdoMi - before})
			}
			continue
		}
		moved := odoRose || (prev != nil && gpsMoved(*prev, r))
		var moving bool
		parkedStop := false // a reported stop: power not "go", or "go" in P
		switch {
		case r.Power == "":
			moving = moved
		case r.Power != "go":
			parkedStop = true
		case parkedGo(r) && !moved:
			// An R2 can report "go" for hours while it sits in Park
			// (heat or cabin on), and "go" with no gear at all. With no
			// driving gear and no odometer or GPS movement, the row is
			// still. Speed is no evidence: it can hold a stale non-zero
			// value for hours while parked. P is a park, ending a trip
			// after TripBreak like any other reported stop, only once the
			// trip has moved in a driving gear: the gear can also read a
			// stale P through a whole drive, and then a short wait at a
			// light is not a park. Otherwise only OdoBreak of stillness
			// ends a trip, as for a blank-power row.
			parkedStop = r.Gear == "P" && drivingGear
		default:
			moving = true
		}
		if !moving {
			if parkedStop {
				// A parking row with a non-go power carries the trip's
				// final odometer, as in Segment. (A "go" row in P only
				// gets here with no odometer rise.)
				if cur != nil && !powerStop && r.OdoMi > cur.EndOdoMi {
					cur.EndOdoMi, cur.End = r.OdoMi, r.At
					if r.SoC > 0 {
						cur.EndSoC = r.SoC
					}
				}
				powerStop = true
			}
			continue
		}
		// Moving. Was the car parked since the last movement? Power said
		// so for TripBreak, or the odometer and GPS stood still for
		// OdoBreak (the rows up to the one before this showed no change),
		// or no rows came for OdoBreak (asleep: a park can hide in the
		// lull, so the trip after it starts fresh).
		lull := gap >= OdoBreak
		if cur != nil {
			still := prev.At.Sub(lastMove)
			if (powerStop && r.At.Sub(lastMove) >= TripBreak) || still >= OdoBreak || lull {
				flush()
			}
		}
		powerStop = false
		if cur == nil {
			cur = &Trip{Start: r.At, StartOdoMi: r.OdoMi, StartSoC: r.SoC}
			if before > 0 && (r.OdoMi == 0 || before < r.OdoMi) {
				// The car may already be moving at its first driving
				// row: the last reading before holds the start odometer.
				cur.StartOdoMi = before
				if prev.SoC > 0 {
					cur.StartSoC = prev.SoC
				}
			}
			switch {
			case prev == nil:
			case lull:
				// When the car set off inside the lull is unknown: the
				// trip starts at this row and holds the miles across it.
				cur.Notes = append(cur.Notes, fmt.Sprintf("no rows for %s before its first moving row: start time is that row's, %.1f mi across the gap counted in it",
					gap.Round(time.Minute), r.OdoMi-before))
			case r.Power == "":
				// Movement seen by comparison happened between the two
				// rows: the trip starts at the last row that saw the car
				// still, and there.
				cur.Start = prev.At
				if prev.SoC > 0 {
					cur.StartSoC = prev.SoC
				}
				addPoint(*prev)
			}
			if cur.Start.Equal(rows[0].At) {
				cur.Notes = append(cur.Notes, "starts at the window's first row: may be the tail of a drive")
			}
		}
		cur.End = r.At
		lastMove = r.At
		if r.Gear == "D" || r.Gear == "R" || r.Gear == "N" {
			drivingGear = true
		}
		if r.OdoMi > cur.EndOdoMi {
			cur.EndOdoMi = r.OdoMi
		}
		if cur.StartOdoMi == 0 && r.OdoMi > 0 {
			cur.StartOdoMi = r.OdoMi
		}
		if r.SoC > 0 {
			if cur.StartSoC == 0 {
				cur.StartSoC = r.SoC
			}
			cur.EndSoC = r.SoC
		}
		addPoint(r)
		if r.SpeedMph > cur.MaxSpeedMph {
			cur.MaxSpeedMph = r.SpeedMph
		}
		if i == len(rows)-1 {
			cur.Notes = append(cur.Notes, "ends at the window's last row: may continue past it")
		}
	}
	flush()
	return out, silences
}

// parkedGo is a "go" row whose gear is P or not reported. With no
// odometer or GPS movement it shows nothing of driving. (The gear can read
// P while the car moves; the odometer and GPS then say so. Speed can't:
// it can stay stale for hours.)
func parkedGo(r Row) bool {
	return r.Gear == "P" || r.Gear == ""
}

func gpsMoved(a, b Row) bool {
	if (a.Lat == 0 && a.Lon == 0) || (b.Lat == 0 && b.Lon == 0) {
		return false
	}
	return haversineM(a.Lat, a.Lon, b.Lat, b.Lon) > GPSMoveM
}

// OdometerRise is the odometer's rise over the rows (last reading minus
// first), the figure the rebuilt trips plus any recorded drives and
// silences should add up to.
func OdometerRise(rows []Row) float64 {
	var first, last float64
	for _, r := range rows {
		if r.OdoMi <= 0 {
			continue
		}
		if first == 0 {
			first = r.OdoMi
		}
		last = r.OdoMi
	}
	return last - first
}

// MakeInsertPlan is the odometer mode's plan: it only adds drives. Every
// stored drive (any source) is left as it is, and a trip that overlaps
// one is dropped and listed, so a drive the recorder did catch inside
// the gap stays the record. It adds no charges: charging_state does not
// come over Parallax, so the recorder kept recording charges through
// the gap; the recovered runs are listed against the stored charges so
// the operator can see that.
func MakeInsertPlan(v Vehicle, since, until time.Time, trips []Trip, chs []Charge, drives, stored []Existing) (Plan, error) {
	p := Plan{Vehicle: v, Since: since, Until: until, InsertOnly: true}
	if !strings.EqualFold(v.Model, "R2") {
		return p, fmt.Errorf("vehicle %s is a %q, not an R2: refusing", v.RivianID, v.Model)
	}
	p.KeptDrives = drives
	for _, t := range trips {
		if o := overlapping(t.Start, t.End, drives); o != nil {
			p.Skipped = append(p.Skipped, fmt.Sprintf("trip %s–%s (%.1f mi) overlaps stored drive %s; kept the stored drive",
				t.Start.UTC().Format(time.RFC3339), t.End.UTC().Format(time.RFC3339), t.DistanceMi(), o.ExternalID))
			continue
		}
		p.InsertDrives = append(p.InsertDrives, t)
		for _, n := range t.Notes {
			p.Notes = append(p.Notes, fmt.Sprintf("trip %s–%s (%.1f mi) %s",
				t.Start.UTC().Format(time.RFC3339), t.End.UTC().Format(time.RFC3339), t.DistanceMi(), n))
		}
		// The odometer moved, so the trip is real; a stored charge that
		// spans it was glued across the drive (no drive was open to end
		// it). Listed for the operator, not changed here.
		if o := overlapping(t.Start, t.End, stored); o != nil {
			p.Notes = append(p.Notes, fmt.Sprintf("trip %s–%s (%.1f mi) falls inside stored charge %s; the charge row is left as it is",
				t.Start.UTC().Format(time.RFC3339), t.End.UTC().Format(time.RFC3339), t.DistanceMi(), o.ExternalID))
		}
	}
	for _, c := range chs {
		what := "no stored charge overlaps"
		if o := overlapping(c.Start, c.End, stored); o != nil {
			what = "stored as " + o.ExternalID
		}
		p.Skipped = append(p.Skipped, fmt.Sprintf("charge run %s–%s %.1f kWh not added (drives only): %s",
			c.Start.UTC().Format(time.RFC3339), c.End.UTC().Format(time.RFC3339), c.EnergyKWh, what))
	}
	return p, nil
}

// PlanDigest is the sha256 of what an insert-only apply writes: each
// trip's start, end and miles, in order. An apply passes the dry run's
// digest and refuses when the plan it computes differs.
func PlanDigest(p Plan) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n", p.Vehicle.RivianID)
	for _, t := range p.InsertDrives {
		fmt.Fprintf(h, "d %d %d %.2f\n", t.Start.UTC().Unix(), t.End.UTC().Unix(), t.DistanceMi())
	}
	for _, c := range p.InsertCharges {
		fmt.Fprintf(h, "c %d %d %.2f\n", c.Start.UTC().Unix(), c.End.UTC().Unix(), c.EnergyKWh)
	}
	return hex.EncodeToString(h.Sum(nil))
}
