//go:build integration

package drivewatch_test

import (
	"context"
	"database/sql"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/drivewatch"
	"github.com/apohor/rivolt/internal/testpg"
)

type fixture struct {
	ctx  context.Context
	t    *testing.T
	pool *sql.DB
	uid  uuid.UUID
}

func newFixture(t *testing.T) *fixture {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	pool, err := db.Open(ctx, testpg.DSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	uid, err := db.EnsureUser(ctx, pool, "drivewatch-"+uuid.NewString()[:8])
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{ctx: ctx, t: t, pool: pool, uid: uid}
}

func (f *fixture) vehicle(name string) string {
	var id string
	if err := f.pool.QueryRowContext(f.ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id) VALUES ($1, $2) RETURNING id::text`,
		f.uid, name+uuid.NewString()[:6]).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// frame writes one vehicle_state row; gear "" and power "" are written as the R2 wrote them in the incident (gear empty, power state null).
func (f *fixture) frame(v string, at time.Time, odo float64, gear, power string) {
	var ps any
	if power != "" {
		ps = power
	}
	if _, err := f.pool.ExecContext(f.ctx, `INSERT INTO vehicle_state (vehicle_id, at, user_id, source, odometer_mi, shift_state, power_state)
		VALUES ($1::uuid, $2, $3, 'live', $4, $5, $6)`, v, at, f.uid, odo, gear, ps); err != nil {
		f.t.Fatal(err)
	}
}

// drive writes a frame every minute from start for n minutes, the odometer rising by mph/60 a minute.
func (f *fixture) driveFrames(v string, start time.Time, n int, odo, mph float64, gear, power string) float64 {
	for i := 0; i <= n; i++ {
		f.frame(v, start.Add(time.Duration(i)*time.Minute), odo, gear, power)
		if i < n {
			odo += mph / 60
		}
	}
	return odo
}

func (f *fixture) driveRow(v string, start, end time.Time) {
	if _, err := f.pool.ExecContext(f.ctx, `INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, source)
		VALUES ($1, $2::uuid, $3, $4, $5, 'live')`, f.uid, v, uuid.NewString(), start, end); err != nil {
		f.t.Fatal(err)
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 0.01 }

func byID(s drivewatch.Summary) map[string]drivewatch.Vehicle {
	m := map[string]drivewatch.Vehicle{}
	for _, v := range s.Vehicles {
		m[v.ID] = v
	}
	return m
}

// A recorded drive, the Dec 2026 R2 shape (moving with gear and power state empty, no drive row), the frames just before a drive row
// opens, a drive still in progress, a jump after a long gap, an odometer glitch, and a rise older than the window.
func TestMeasureCountsMilesNoDriveCovers(t *testing.T) {
	f := newFixture(t)
	now := time.Now().UTC().Truncate(time.Second)

	recorded := f.vehicle("recorded") // a normal drive: frames from 3 minutes before the row opens to its close
	s := now.Add(-2 * time.Hour)
	f.driveFrames(recorded, s.Add(-3*time.Minute), 33, 1000, 30, "D", "go") // 16.5 mi
	f.driveRow(recorded, s, s.Add(30*time.Minute))

	inProgress := f.vehicle("in-progress") // the drive row is open and its ended_at is the latest frame
	s2 := now.Add(-20 * time.Minute)
	f.driveFrames(inProgress, s2, 19, 500, 60, "D", "go") // 19 mi
	f.driveRow(inProgress, s2, now.Add(-time.Minute))

	blind := f.vehicle("blind")                                         // the R2 miss: moving, gear and power state empty, no drive
	f.driveFrames(blind, now.Add(-90*time.Minute), 20, 200, 30, "", "") // 10 mi

	gearOnly := f.vehicle("gear-only") // gear present but power state empty, and recorded: blind but not unrecorded
	s3 := now.Add(-60 * time.Minute)
	f.driveFrames(gearOnly, s3, 10, 50, 30, "D", "") // 5 mi
	f.driveRow(gearOnly, s3, s3.Add(10*time.Minute))

	gap := f.vehicle("gap") // out of reach for an hour: the jump does not count
	f.frame(gap, now.Add(-2*time.Hour), 300, "P", "sleep")
	f.frame(gap, now.Add(-1*time.Hour), 340, "P", "ready")

	glitch := f.vehicle("glitch") // a 200 mi jump in a minute is not a drive
	f.frame(glitch, now.Add(-30*time.Minute), 100, "P", "ready")
	f.frame(glitch, now.Add(-29*time.Minute), 300, "P", "ready")

	old := f.vehicle("old") // an unrecorded drive that ended before the window
	f.driveFrames(old, now.Add(-4*time.Hour), 30, 10, 30, "", "")

	got, err := drivewatch.Measure(f.ctx, f.pool, now)
	if err != nil {
		t.Fatal(err)
	}
	vs := byID(got)
	if len(got.Vehicles) != 2 {
		t.Fatalf("vehicles with unrecorded or blind miles = %+v, want blind and gear-only only", got.Vehicles)
	}
	if v := vs[blind]; !near(v.Unrecorded, 10) || !near(v.Blind, 10) || !near(v.Moved, 10) {
		t.Errorf("blind = %+v, want 10 mi moved, unrecorded and blind", v)
	}
	if v := vs[gearOnly]; !near(v.Unrecorded, 0) || !near(v.Blind, 5) {
		t.Errorf("gear-only = %+v, want 5 mi blind and 0 unrecorded", v)
	}
	if got.Vehicles[0].ID != blind {
		t.Errorf("first vehicle = %s, want the one with the most unrecorded miles", got.Vehicles[0].ID)
	}
	// Moved: recorded 16.5 + in progress 19 + blind 10 + gear-only 5. The gap, the glitch and the old drive add nothing.
	if !near(got.Moved, 50.5) {
		t.Errorf("fleet moved = %.2f, want 50.5", got.Moved)
	}
}

// A drive row that opened more than coverBefore after the first moving frame leaves those first miles unrecorded; one that closed long
// before a later move does not cover it.
func TestMeasureCoverageEdges(t *testing.T) {
	f := newFixture(t)
	now := time.Now().UTC().Truncate(time.Second)

	late := f.vehicle("late")
	s := now.Add(-2 * time.Hour)
	f.driveFrames(late, s, 30, 0, 30, "D", "go") // 15 mi over 30 minutes
	f.driveRow(late, s.Add(20*time.Minute), s.Add(30*time.Minute))

	after := f.vehicle("after") // a drive closed, then the truck moved again 30 minutes later with nothing recorded
	f.driveFrames(after, s, 10, 0, 30, "D", "go")
	f.driveRow(after, s, s.Add(10*time.Minute))
	f.driveFrames(after, s.Add(40*time.Minute), 10, 5, 30, "D", "go")

	got, err := drivewatch.Measure(f.ctx, f.pool, now)
	if err != nil {
		t.Fatal(err)
	}
	vs := byID(got)
	// late: frames at minutes 1..9 are more than 10 minutes before the row opened (minute 20): 9 one-minute rises of 0.5 mi.
	if v := vs[late]; !near(v.Unrecorded, 4.5) || !near(v.Blind, 0) {
		t.Errorf("late = %+v, want 4.5 mi unrecorded", v)
	}
	// after: the second move starts 30 minutes after the close, past coverAfter. Its first frame's rise is across a 30-minute gap
	// (5 -> 5, none), then 10 one-minute rises of 0.5 mi.
	if v := vs[after]; !near(v.Unrecorded, 5) {
		t.Errorf("after = %+v, want 5 mi unrecorded", v)
	}
}

// The Dec 2026 R2 shape: frames every 7 s, the odometer moving in whole-kilometre steps (0.62 mi), gear a stale P and power go, no
// drive row. Each step lands seconds after the frame before it; measured frame to frame it read as a glitch and only a fraction of
// the drive was counted. Every step counts now, and a real one-frame glitch on a truck parked for hours still does not.
func TestMeasureCountsKilometreSteps(t *testing.T) {
	f := newFixture(t)
	now := time.Now().UTC().Truncate(time.Second)

	r2 := f.vehicle("km-steps")
	start := now.Add(-80 * time.Minute)
	f.frame(r2, start.Add(-5*time.Minute), 4000, "P", "go")
	const km = 17
	dist := 0.0 // km driven, at 40 mph
	at := start
	for int(dist) < km {
		f.frame(r2, at, 4000+float64(int(dist))*0.621371, "P", "go")
		dist += 40 / 0.621371 * 7 / 3600
		at = at.Add(7 * time.Second)
	}
	f.frame(r2, at, 4000+km*0.621371, "P", "go")
	f.frame(r2, at.Add(time.Minute), 4000+km*0.621371, "P", "ready")

	parkedGlitch := f.vehicle("parked-glitch") // parked for hours, frames every 10 minutes, then a 200 mi one-frame jump
	for i := 0; i < 15; i++ {
		f.frame(parkedGlitch, now.Add(-time.Duration(150-10*i)*time.Minute), 100, "P", "sleep")
	}
	f.frame(parkedGlitch, now.Add(-5*time.Minute), 300, "P", "sleep")

	awakeGlitch := f.vehicle("awake-glitch") // parked and awake, frames every 30 s, then a 10 mi one-frame jump after a 20-minute hold
	for i := 0; i < 40; i++ {
		f.frame(awakeGlitch, now.Add(-30*time.Minute).Add(time.Duration(i*30)*time.Second), 500, "P", "go")
	}
	f.frame(awakeGlitch, now.Add(-30*time.Minute).Add(40*30*time.Second), 510, "P", "go")

	got, err := drivewatch.Measure(f.ctx, f.pool, now)
	if err != nil {
		t.Fatal(err)
	}
	vs := byID(got)
	want := km * 0.621371
	if v := vs[r2]; !near(v.Unrecorded, want) || !near(v.Moved, want) || !near(v.Blind, 0) {
		t.Errorf("km-steps = %+v, want %.2f mi moved and unrecorded, none blind", v, want)
	}
	if v, ok := vs[parkedGlitch]; ok {
		t.Errorf("parked-glitch = %+v, want the jump skipped", v)
	}
	if v, ok := vs[awakeGlitch]; ok {
		t.Errorf("awake-glitch = %+v, want the jump skipped", v)
	}
}
