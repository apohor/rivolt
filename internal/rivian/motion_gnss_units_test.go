package rivian

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// An R2's Parallax gnss frame carries its fix time (field 10) as GPS seconds or unix seconds, not epoch milliseconds like an R1's; read
// as milliseconds it lands in January 1970. Those fixes then never count as new beside a vehicleState fix with a real time, and two of
// them never read as one movement, so a gearless drive on an R2 opened late or not at all.
func gnssRawTime(unit string, at time.Time) int64 {
	switch unit {
	case "", "unix_ms":
		return at.UnixMilli()
	case "unix_s":
		return at.Unix()
	case "gps_s":
		return at.Unix() - gpsToUnixSeconds
	}
	panic(unit)
}

func TestGearlessDriveWithGnssFixTimeUnits(t *testing.T) {
	for _, unit := range []string{"unix_ms", "unix_s", "gps_s"} {
		t.Run(unit, func(t *testing.T) {
			events, miles, _, _ := gearlessCorpus(17, 1.5)
			r := gearlessRun("R2")
			haveVS := false
			for _, e := range events {
				if e.Kind == "fix" {
					if !haveVS {
						vsPush(r, e.T-1, *e.Along, 0, -1) // a vehicleState fix with a real time is in the cache before the first gnss frame
						haveVS = true
					}
					r.clock = r.at(e.T)
					r.m.applyDynamicsGNSS(context.Background(), replayVehicle, &DynamicsGNSS{Latitude: *e.Along / 111320, Longitude: 1,
						SpeedMS: *e.MPH / kphToMi / 3.6, TimestampMs: gnssRawTime(unit, r.clock)})
					// What prod showed: a second later a vehicleState push carries the same fix with a real time and no speed of its own.
					vsPush(r, e.T+1, *e.Along, 0, -1)
					continue
				}
				r.run(t, []corpusEvent{e})
			}
			s := r.m.sessions[replayVehicle]
			dist := 0.0
			if lc := s.lastClosed; lc != nil {
				dist = r.m.liveDriveRow(replayVehicle, lc).DistanceMi
			}
			t.Logf("%s: drives=%d dist=%.2f miles=%.2f", unit, s.driveCounter, dist, miles)
			if s.driveCounter != 1 {
				t.Fatalf("%s: want 1 drive, got %d", unit, s.driveCounter)
			}
			if fmt.Sprintf("%.1f", dist) != fmt.Sprintf("%.1f", miles) {
				t.Errorf("%s: distance %.2f, want the odometer's %.2f", unit, dist, miles)
			}
		})
	}
}

func TestGnssFixTime(t *testing.T) {
	now := time.Date(2026, 12, 13, 18, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		raw  int64
		want time.Time
	}{
		{"epoch ms", now.Add(-3 * time.Second).UnixMilli(), now.Add(-3 * time.Second)},
		{"unix seconds", now.Add(-3 * time.Second).Unix(), now.Add(-3 * time.Second).Truncate(time.Second)},
		{"gps seconds", now.Add(-11*time.Second).Unix() - gpsToUnixSeconds, now.Add(-11 * time.Second)},
		{"parked fix hours old in ms", now.Add(-5 * time.Hour).UnixMilli(), now.Add(-5 * time.Hour)},
		{"none", 0, time.Time{}},
		{"nonsense", 12345, time.Time{}},
	} {
		if got := gnssFixTime(tc.raw, now); !got.Equal(tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
