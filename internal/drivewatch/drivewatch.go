// Package drivewatch compares the miles each vehicle drove with the miles the recorder kept as drives: the guard for "a truck drives and no
// drive is recorded". Health, pods and frame counts all look fine in that failure, because frames keep arriving; only the drives are missing.
// In Dec 2026 an R2 whose Parallax probe failed at monitor start kept sending odometer and GPS frames with gear and power state empty, so no
// drive was opened, for days, and nothing alerted.
//
// Every few minutes it reads the last few hours of vehicle_state and, per vehicle, adds up the odometer rise between consecutive frames
// (miles moved). A rise counts as unrecorded when no drive row covers its frame's time. Drive rows are written when a drive opens and their
// ended_at moves with it, so a drive in progress covers its frames. It also adds up the miles moved on frames whose gear or power state is
// empty (blind): the cause behind the Dec 2026 misses, since gear and power state are what open a drive.
//
// Only rises between frames at most maxGap apart count. A truck that was out of reach (or a stream that was down) for hours comes back with
// the whole trip in one jump; that is a different failure, and a jump also comes from a truck parked out of coverage that we cannot fix. A rise
// faster than maxMilesPerMinute is an odometer glitch (a one-frame jump far beyond any speed has been seen) and is skipped. The speed of a rise
// up to one odometer step (maxStepMi) is measured over the time the odometer held its previous reading (at most maxGap), not over the
// gap to the frame before: an R2's odometer
// can move in whole-kilometre steps (0.62 mi) while frames come every few seconds, so each step lands a few seconds after the frame before it.
// Measured frame to frame, a step at highway speed read as several miles a minute and was skipped as a glitch, so in Dec 2026 a whole drive
// with no drive row was counted as a small fraction of its miles.
package drivewatch

import (
	"context"
	"database/sql"
	"sort"
	"time"
)

const (
	// Window is how far back each measurement looks. Unrecorded miles stay counted this long after the last one, so an alert on them
	// resolves about this long after recording works again.
	Window = 3 * time.Hour
	// maxGap is the longest time between two frames whose odometer rise still counts. Frames arrive every few seconds while driving and
	// every few minutes while asleep.
	maxGap = 15 * time.Minute
	// maxMilesPerMinute (120 mph) caps a plausible rise between two frames.
	maxMilesPerMinute = 2.0
	// maxStepMi is one whole-kilometre odometer step (0.62 mi) with room for rounding. A rise up to it is rated over how long the
	// odometer held its previous reading; a bigger one over the time since the frame before, so a one-frame jump on a parked, awake truck
	// is still skipped.
	maxStepMi = 0.65
	// A drive row covers a frame from coverBefore before it started (the first moving frames come before the recorder opens the row) to
	// coverAfter after it ended (the last odometer tick can land after the close).
	coverBefore = 10 * time.Minute
	coverAfter  = 5 * time.Minute
	// driveLookback bounds the drive lookup so it uses the (vehicle_id, started_at) index. A drive open for longer than this does not cover.
	driveLookback = 48 * time.Hour
	// MaxVehicles caps how many vehicles are exported by label: the ones with the most unrecorded, then blind, miles.
	MaxVehicles = 20
)

// Vehicle is one vehicle's figures over the window, in miles. ID is the vehicle's internal uuid.
type Vehicle struct {
	ID         string
	Moved      float64 // odometer rise that counts (see the package comment)
	Unrecorded float64 // the part of Moved that no drive row covers
	Blind      float64 // the part of Moved on frames with gear or power state empty
}

// Summary is one measurement: Moved is the whole fleet's counted rise (a sanity figure: it is not 0 while anyone drives), and Vehicles the
// vehicles with any unrecorded or blind miles, most unrecorded first.
type Summary struct {
	Moved    float64
	Vehicles []Vehicle
}

// Measure reads the window ending at now for every vehicle (pass the system pool: it must see every user's rows).
func Measure(ctx context.Context, db *sql.DB, now time.Time) (Summary, error) {
	// The frames of the window plus maxGap before it, so the window's first frame has the frame before it. lag() runs before the WHERE of
	// the outer select, so the extra frames only serve as the first rise's starting point.
	rows, err := db.QueryContext(ctx, `
		WITH f0 AS (
			SELECT vehicle_id, at, odometer_mi,
			       (coalesce(shift_state, '') = '' OR coalesce(power_state, '') = '') AS blind,
			       CASE WHEN lag(odometer_mi) OVER w IS DISTINCT FROM odometer_mi THEN 1 ELSE 0 END AS chg
			  FROM vehicle_state
			 WHERE at > $1::timestamptz - make_interval(secs => $2::float8 + $3::float8) AND at <= $1::timestamptz
			   AND odometer_mi IS NOT NULL
			WINDOW w AS (PARTITION BY vehicle_id ORDER BY at)
		), f1 AS (
			SELECT *, sum(chg) OVER (PARTITION BY vehicle_id ORDER BY at) AS reading FROM f0
		), f2 AS (
			SELECT *, min(at) OVER (PARTITION BY vehicle_id, reading) AS reading_since FROM f1
		), f AS (
			SELECT vehicle_id, at, blind,
			       odometer_mi - lag(odometer_mi) OVER w AS d,
			       extract(epoch FROM at - lag(at) OVER w) AS gap_s,
			       least(extract(epoch FROM at - lag(reading_since) OVER w), $3::float8) AS held_s
			  FROM f2
			WINDOW w AS (PARTITION BY vehicle_id ORDER BY at)
		), moved AS (
			SELECT f.vehicle_id, f.d, f.blind,
			       EXISTS (SELECT 1 FROM drives dr
			                WHERE dr.vehicle_id = f.vehicle_id
			                  AND dr.started_at <= f.at + make_interval(secs => $5::float8)
			                  AND dr.started_at > f.at - make_interval(secs => $7::float8)
			                  AND dr.ended_at >= f.at - make_interval(secs => $6::float8)) AS covered
			  FROM f
			 WHERE f.at > $1::timestamptz - make_interval(secs => $2::float8)
			   AND f.d > 0 AND f.gap_s <= $3::float8 AND f.d <= $4::float8 * (CASE WHEN f.d <= $8::float8 THEN f.held_s ELSE f.gap_s END) / 60
		)
		SELECT vehicle_id::text, sum(d),
		       coalesce(sum(d) FILTER (WHERE NOT covered), 0),
		       coalesce(sum(d) FILTER (WHERE blind), 0)
		  FROM moved GROUP BY vehicle_id`,
		now, Window.Seconds(), maxGap.Seconds(), maxMilesPerMinute, coverBefore.Seconds(), coverAfter.Seconds(), driveLookback.Seconds(), maxStepMi)
	if err != nil {
		return Summary{}, err
	}
	defer rows.Close()
	var s Summary
	for rows.Next() {
		var v Vehicle
		if err := rows.Scan(&v.ID, &v.Moved, &v.Unrecorded, &v.Blind); err != nil {
			return Summary{}, err
		}
		s.Moved += v.Moved
		if v.Unrecorded > 0 || v.Blind > 0 {
			s.Vehicles = append(s.Vehicles, v)
		}
	}
	if err := rows.Err(); err != nil {
		return Summary{}, err
	}
	sort.Slice(s.Vehicles, func(i, j int) bool {
		a, b := s.Vehicles[i], s.Vehicles[j]
		if a.Unrecorded != b.Unrecorded {
			return a.Unrecorded > b.Unrecorded
		}
		if a.Blind != b.Blind {
			return a.Blind > b.Blind
		}
		return a.ID < b.ID
	})
	return s, nil
}

// Label is the vehicle label exported for id: the first 8 characters of the internal uuid. It names the vehicle for the team (the uuid is
// the vehicles row's own id, not a VIN or a Rivian id) and is stable across measurements.
func Label(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// Run measures every interval until ctx ends and reports each good Summary (a failed read goes to onError and reports nothing). Every
// replica runs it, like chargewatch: the read is small (a few hours of frames) and a gauge every pod exports does not drop out when one pod
// goes away.
func Run(ctx context.Context, db *sql.DB, every time.Duration, clock func() time.Time, report func(Summary), onError func(error)) {
	if db == nil || report == nil {
		return
	}
	read := func() {
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		s, err := Measure(rctx, db, clock())
		if err != nil {
			// The gauges keep their last values on an error, which would read as "all clear": the caller logs it and the last-success
			// timestamp stops moving, which the infra alert watches.
			if onError != nil {
				onError(err)
			}
			return
		}
		report(s)
	}
	read()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			read()
		}
	}
}
