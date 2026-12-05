package r2

import (
	"math"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// An R2 off Parallax: power blank, odometer in whole kilometres (0.62 mi
// steps), a row about every minute while it moves and every five minutes
// while parked awake. Synthetic rows only.
const km = 0.621371

type orow struct {
	sec int
	odo float64 // km steps from the base
	lat float64 // degrees north of the base; 0 keeps the base
}

func blankRows(steps []orow) []Row {
	out := make([]Row, len(steps))
	for i, s := range steps {
		out[i] = Row{At: at(s.sec), OdoMi: 20000 + s.odo*km, SoC: 70 - s.odo/5, Lat: 34 + s.lat, Lon: -118}
	}
	return out
}

func TestOdometerTrips(t *testing.T) {
	cases := []struct {
		name  string
		steps []orow
		want  [][3]float64 // start sec, end sec, km
	}{
		{"parked, drive a minute a row, parked: one trip from the last still row", []orow{
			{0, 0, 0}, {300, 0, 0}, {600, 0, 0}, {660, 1, 0.01}, {720, 2, 0.02}, {780, 3, 0.03}, {840, 3, 0.03}, {1140, 3, 0.03}, {1440, 3, 0.03},
		}, [][3]float64{{600, 780, 3}}},
		{"a 5-min stop with the odometer still stays one trip", []orow{
			{0, 0, 0}, {60, 1, 0.01}, {120, 2, 0.02}, {180, 2, 0.02}, {420, 2, 0.02}, {480, 3, 0.03}, {540, 4, 0.04}, {900, 4, 0.04}, {1500, 4, 0.04},
		}, [][3]float64{{0, 540, 4}}},
		{"still for 10 min: two trips", []orow{
			{0, 0, 0}, {60, 1, 0.01}, {120, 2, 0.02}, {420, 2, 0.02}, {720, 2, 0.02}, {780, 3, 0.03}, {840, 5, 0.05}, {1140, 5, 0.05}, {1440, 5, 0.05},
		}, [][3]float64{{0, 120, 2}, {720, 840, 3}}},
		{"odometer still but GPS moving (slow traffic): no split", []orow{
			{0, 0, 0}, {60, 1, 0.01}, {120, 2, 0.02}, {420, 2, 0.025}, {720, 2, 0.03}, {780, 3, 0.035}, {1080, 3, 0.035}, {1700, 3, 0.035},
		}, [][3]float64{{0, 780, 3}}},
		{"GPS wander under 150 m while parked is no trip", []orow{
			{0, 0, 0}, {300, 0, 0.0005}, {600, 0, 0}, {900, 0, 0.001}, {1200, 0, 0},
		}, nil},
		{"one odometer step is a trip (the odometer counts whole km)", []orow{
			{0, 0, 0}, {300, 0, 0}, {360, 1, 0.006}, {660, 1, 0.006},
		}, [][3]float64{{300, 360, 1}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, sil := OdometerTrips(blankRows(c.steps))
			if len(sil) != 0 {
				t.Errorf("silences %+v", sil)
			}
			if len(got) != len(c.want) {
				t.Fatalf("%d trips %+v, want %d", len(got), got, len(c.want))
			}
			for i, w := range c.want {
				g := got[i]
				if g.Start != at(int(w[0])) || g.End != at(int(w[1])) || math.Abs(g.DistanceMi()-w[2]*km) > 1e-9 {
					t.Errorf("trip %d: %s → %s %.3f mi, want %v → %v %.3f mi", i,
						g.Start.Sub(t0), g.End.Sub(t0), g.DistanceMi(), w[0], w[1], w[2]*km)
				}
			}
		})
	}
}

// A trip starts where the car was last seen still: its odometer, SoC and
// position come from that row, so trip miles equal the odometer's rise.
func TestOdometerTripFields(t *testing.T) {
	rows := blankRows([]orow{{0, 0, 0}, {300, 0, 0}, {360, 2, 0.02}, {420, 4, 0.04}, {720, 4, 0.04}})
	trips, _ := OdometerTrips(rows)
	if len(trips) != 1 {
		t.Fatalf("%d trips", len(trips))
	}
	tr := trips[0]
	if tr.StartOdoMi != rows[1].OdoMi || tr.EndOdoMi != rows[3].OdoMi || tr.StartSoC != rows[1].SoC || tr.EndSoC != rows[3].SoC {
		t.Errorf("ends %+v", tr)
	}
	if tr.StartLat != rows[1].Lat || tr.EndLat != rows[3].Lat || len(tr.Path) != 3 {
		t.Errorf("path %d points, start %v end %v", len(tr.Path), tr.StartLat, tr.EndLat)
	}
	if tr.MaxSpeedMph != 0 {
		t.Errorf("max speed %v: no speed is reported off Parallax, none is made up", tr.MaxSpeedMph)
	}
	if math.Abs(OdometerRise(rows)-tr.DistanceMi()) > 1e-9 {
		t.Errorf("rise %.3f, trip %.3f", OdometerRise(rows), tr.DistanceMi())
	}
}

// Rows whose power is reported still follow power, as Segment does: a
// "ready" row stops the trip after TripBreak even though the gap to the
// next movement is under OdoBreak.
func TestOdometerTripsPowerRowsFollowPower(t *testing.T) {
	rows := []Row{
		{At: at(0), Power: "ready", OdoMi: 100, SoC: 50},
		{At: at(60), Power: "go", Gear: "D", OdoMi: 100, SoC: 50},
		{At: at(120), Power: "go", Gear: "D", OdoMi: 101, SoC: 49},
		{At: at(150), Power: "ready", OdoMi: 101.6, SoC: 49}, // parking row: final odometer
		{At: at(400), Power: "ready", OdoMi: 101.6, SoC: 49},
		{At: at(460), Power: "", OdoMi: 102.2, SoC: 48}, // power lost, moving by odometer
		{At: at(520), Power: "", OdoMi: 102.8, SoC: 48},
		{At: at(820), Power: "", OdoMi: 102.8, SoC: 48},
	}
	trips, _ := OdometerTrips(rows)
	if len(trips) != 2 {
		t.Fatalf("%d trips %+v, want 2", len(trips), trips)
	}
	if trips[0].Start != at(60) || trips[0].End != at(150) || math.Abs(trips[0].DistanceMi()-1.6) > 1e-9 {
		t.Errorf("power trip %+v", trips[0])
	}
	if trips[1].Start != at(400) || trips[1].End != at(520) || math.Abs(trips[1].DistanceMi()-1.2) > 1e-9 {
		t.Errorf("odometer trip %+v", trips[1])
	}
}

// An odometer rise across a telemetry silence has no times: it is
// reported, not made into a trip, and it ends the trip before it.
func TestOdometerTripsSilence(t *testing.T) {
	rows := blankRows([]orow{{0, 0, 0}, {60, 1, 0.01}, {120, 2, 0.02}, {120 + 45*60, 30, 0.3}, {120 + 46*60, 30, 0.3}})
	trips, sil := OdometerTrips(rows)
	if len(trips) != 1 || trips[0].End != at(120) {
		t.Fatalf("trips %+v", trips)
	}
	if len(sil) != 1 || math.Abs(sil[0].Miles-28*km) > 1e-9 || sil[0].From != at(120) {
		t.Fatalf("silences %+v", sil)
	}
}

func TestMakeInsertPlan(t *testing.T) {
	v := Vehicle{ID: uuid.New(), UserID: uuid.New(), RivianID: "01-000000001", Model: "R2", PackKWh: 91.5}
	since, until := at(0), at(86400)
	stored := Existing{ExternalID: "live_x_d_5", Start: at(5000), End: at(6000), Miles: 3, Source: "live", UserEdited: true}
	imported := Existing{ExternalID: "imp_1", Start: at(-500), End: at(100), Miles: 1, Source: "import"}
	trips := []Trip{
		{Start: at(200), End: at(800), StartOdoMi: 1, EndOdoMi: 5},
		{Start: at(5500), End: at(7000), StartOdoMi: 5, EndOdoMi: 9}, // overlaps the stored drive
		{Start: at(6000), End: at(6500), StartOdoMi: 9, EndOdoMi: 10},
	}
	chs := []Charge{{Start: at(9000), End: at(9500), EnergyKWh: 3}, {Start: at(20000), End: at(21000), EnergyKWh: 5}}
	// The second stored charge spans the first trip (glued across it).
	storedCh := []Existing{{ExternalID: "live_x_c_9", Start: at(9100), End: at(9600)}, {ExternalID: "live_x_c_1", Start: at(100), End: at(1000)}}

	// Stored drives of any source, edited or crossing the window, are
	// kept, never a reason to refuse.
	p, err := MakeInsertPlan(v, since, until, trips, chs, []Existing{imported, stored}, storedCh)
	if err != nil {
		t.Fatal(err)
	}
	if !p.InsertOnly || len(p.DeleteDrives) != 0 || len(p.KeptDrives) != 2 || len(p.InsertCharges) != 0 {
		t.Fatalf("plan %+v", p)
	}
	if len(p.InsertDrives) != 2 || p.InsertDrives[0].Start != at(200) || p.InsertDrives[1].Start != at(6000) {
		t.Fatalf("insert %+v", p.InsertDrives)
	}
	var tripSkips, chargeSkips int
	for _, s := range p.Skipped {
		switch {
		case strings.HasPrefix(s, "trip ") && strings.Contains(s, "live_x_d_5"):
			tripSkips++
		case strings.HasPrefix(s, "charge run "):
			chargeSkips++
		}
	}
	if tripSkips != 1 || chargeSkips != 2 {
		t.Errorf("skipped %q", p.Skipped)
	}
	if len(p.Notes) != 1 || !strings.Contains(p.Notes[0], "live_x_c_1") {
		t.Errorf("notes %q, want the trip inside stored charge live_x_c_1", p.Notes)
	}

	d1 := PlanDigest(p)
	p.InsertDrives[0].End = at(801)
	if PlanDigest(p) == d1 {
		t.Error("digest ignores a trip's end")
	}

	if _, err := MakeInsertPlan(Vehicle{RivianID: "01-000000002", Model: "R1S"}, since, until, trips, nil, nil, nil); err == nil {
		t.Error("an R1 accepted")
	}
}

// A drive, then no rows for 20 min (asleep), then a first row that has
// already moved: a park can hide in the lull, so that is two trips, and
// the second starts at its first row (not 20 min early) with a note.
func TestOdometerTripsLullSplits(t *testing.T) {
	rows := blankRows([]orow{
		{0, 0, 0}, {60, 1, 0.01}, {120, 2, 0.02}, {180, 3, 0.03},
		{1380, 5, 0.05}, {1440, 6, 0.06}, {1500, 7, 0.07},
		{1800, 7, 0.07}, {2100, 7, 0.07}, {2700, 7, 0.07},
	})
	trips, _ := OdometerTrips(rows)
	if len(trips) != 2 {
		t.Fatalf("%d trips %+v, want 2", len(trips), trips)
	}
	if trips[0].End != at(180) || trips[1].Start != at(1380) || trips[1].End != at(1500) {
		t.Errorf("trips %s→%s, %s→%s", trips[0].Start.Sub(t0), trips[0].End.Sub(t0), trips[1].Start.Sub(t0), trips[1].End.Sub(t0))
	}
	if math.Abs(trips[1].DistanceMi()-4*km) > 1e-9 {
		t.Errorf("second trip %.3f mi, want the 4 km from the last reading", trips[1].DistanceMi())
	}
	if len(trips[1].Notes) != 1 || !strings.Contains(trips[1].Notes[0], "no rows for 20m") {
		t.Errorf("notes %q", trips[1].Notes)
	}
}

// A trip at either edge of the window may be part of a longer drive.
func TestOdometerTripsEdgeNotes(t *testing.T) {
	trips, _ := OdometerTrips(blankRows([]orow{{0, 3, 0.03}, {60, 4, 0.04}, {120, 5, 0.05}, {420, 5, 0.05}, {720, 6, 0.06}}))
	if len(trips) != 1 {
		t.Fatalf("%d trips", len(trips))
	}
	n := strings.Join(trips[0].Notes, "|")
	if !strings.Contains(n, "first row") || !strings.Contains(n, "last row") {
		t.Errorf("notes %q", trips[0].Notes)
	}
	// The plan carries trip notes.
	v := Vehicle{RivianID: "01-000000001", Model: "R2"}
	p, err := MakeInsertPlan(v, at(0), at(1000), trips, nil, nil, nil)
	if err != nil || len(p.Notes) != 2 {
		t.Fatalf("plan notes %q err %v", p.Notes, err)
	}
}

// A row with a blank odometer doesn't hide a rise: movement is measured
// from the last real reading.
func TestOdometerTripsBlankOdometerRow(t *testing.T) {
	rows := blankRows([]orow{{0, 0, 0}, {300, 0, 0}, {360, 1, 0}, {420, 2, 0}, {720, 2, 0}, {1020, 2, 0}})
	rows[2].OdoMi = 0 // the first moving row's odometer is blank
	trips, _ := OdometerTrips(rows)
	if len(trips) != 1 || trips[0].Start != at(360) || math.Abs(trips[0].DistanceMi()-2*km) > 1e-9 {
		t.Fatalf("trips %+v", trips)
	}
}

// An R2 can sit in Park reporting power "go" for hours (cabin or heat
// on). With no speed and no odometer or GPS movement those rows are a
// stop: eight hours of them, then a real drive, give one short trip,
// not one that starts eight hours early.
func TestOdometerTripsGoInParkIsAStop(t *testing.T) {
	var rows []Row
	odo, lat := 20000.0, 34.0
	add := func(sec int, gear string, dkm, mph float64) {
		odo += dkm * km
		rows = append(rows, Row{At: at(sec), Power: "go", Gear: gear, OdoMi: odo, SoC: 60, SpeedMph: mph, Lat: lat, Lon: -118})
	}
	// Eight hours in P, "go", still. The speed field holds a stale
	// non-zero value, as it did on the real car: it is not movement.
	const stale = 8.77
	for s := 0; s < 8*3600; s += 75 {
		add(s, "P", 0, stale)
	}
	for s := 8 * 3600; s < 8*3600+600; s += 75 { // and some with no gear
		add(s, "", 0, stale)
	}
	start := 8*3600 + 600
	// The drive. The gear still reads P, as it did on the real car; the
	// GPS moves about 900 m a row, so the rows between odometer steps
	// are driving.
	for i := 0; i < 20; i++ {
		dkm := 0.0
		if i%2 == 1 {
			dkm = 1
		}
		lat += 0.008
		add(start+60*(i+1), "P", dkm, 35)
	}
	end := start + 60*20
	add(end+60, "P", 0, 50) // parked, still "go", a stale speed again
	add(end+120, "P", 0, 50)
	rows = append(rows, Row{At: at(end + 300), Power: "sleep", Gear: "P", OdoMi: odo, SoC: 59})

	trips, _ := OdometerTrips(rows)
	if len(trips) != 1 {
		t.Fatalf("%d trips %+v, want 1", len(trips), trips)
	}
	tr := trips[0]
	if tr.Start.Before(at(start)) || tr.End != at(end) || math.Abs(tr.DistanceMi()-10*km) > 1e-9 {
		t.Errorf("trip %s → %s %.2f mi, want from %s to %s, 10 km", tr.Start.Sub(t0), tr.End.Sub(t0), tr.DistanceMi(),
			at(start).Sub(t0), at(end).Sub(t0))
	}
	if tr.MaxSpeedMph != 35 {
		t.Errorf("max speed %v", tr.MaxSpeedMph)
	}
}

// "go" in P is a stop like "ready": a park of TripBreak between two
// drives splits them, even though the odometer stood still for less than
// OdoBreak. "go" with no gear is not a stop on its own: under OdoBreak
// of stillness it stays one trip.
func TestOdometerTripsGoInParkBreaks(t *testing.T) {
	mk := func(gear string) []Row {
		odo := 100.0
		var rows []Row
		add := func(sec int, g string, dkm, mph float64) {
			odo += dkm * km
			rows = append(rows, Row{At: at(sec), Power: "go", Gear: g, OdoMi: odo, SoC: 50, SpeedMph: mph})
		}
		add(0, "D", 0, 0)
		add(60, "D", 1, 30)
		add(120, "D", 1, 30)
		for s := 180; s <= 420; s += 60 { // 5 min still
			add(s, gear, 0, 0)
		}
		add(480, "D", 1, 30)
		add(540, "D", 1, 30)
		rows = append(rows, Row{At: at(900), Power: "ready", Gear: "P", OdoMi: odo, SoC: 50})
		return rows
	}
	if trips, _ := OdometerTrips(mk("P")); len(trips) != 2 {
		t.Errorf("go in P for 5 min after driving in D: %d trips, want 2", len(trips))
	}
	if trips, _ := OdometerTrips(mk("")); len(trips) != 1 {
		t.Errorf("go with no gear for 5 min: %d trips, want 1", len(trips))
	}
}

// The gear can read a stale P through a whole drive. A short wait (at a
// light) with P showing is then not a park: with no driving gear seen in
// the trip, only OdoBreak of stillness ends it.
func TestOdometerTripsStalePDriveKeepsShortStop(t *testing.T) {
	odo, lat := 100.0, 34.0
	var rows []Row
	add := func(sec int, dkm, dlat float64) {
		odo += dkm * km
		lat += dlat
		rows = append(rows, Row{At: at(sec), Power: "go", Gear: "P", OdoMi: odo, SoC: 50, SpeedMph: 30, Lat: lat, Lon: -118})
	}
	add(0, 0, 0)
	for s := 60; s <= 300; s += 60 {
		add(s, 1, 0.008)
	}
	for s := 360; s <= 540; s += 60 { // four minutes still at a light
		add(s, 0, 0)
	}
	for s := 600; s <= 840; s += 60 {
		add(s, 1, 0.008)
	}
	rows = append(rows, Row{At: at(1200), Power: "ready", Gear: "P", OdoMi: odo, SoC: 50})
	trips, _ := OdometerTrips(rows)
	if len(trips) != 1 || math.Abs(trips[0].DistanceMi()-10*km) > 1e-9 {
		t.Fatalf("%d trips %+v, want 1 of 10 km", len(trips), trips)
	}
}

// A "go" row in P with no speed and no GPS still moves when the odometer
// rises.
func TestOdometerTripsGoInParkOdometerRiseMoves(t *testing.T) {
	var rows []Row
	odo := 100.0
	rows = append(rows, Row{At: at(0), Power: "go", Gear: "P", OdoMi: odo, SoC: 50})
	for s := 60; s <= 480; s += 60 {
		odo += km
		rows = append(rows, Row{At: at(s), Power: "go", Gear: "P", OdoMi: odo, SoC: 50})
	}
	trips, _ := OdometerTrips(rows)
	if len(trips) != 1 || math.Abs(trips[0].DistanceMi()-8*km) > 1e-9 {
		t.Fatalf("%d trips %+v, want 1 of 8 km", len(trips), trips)
	}
}
