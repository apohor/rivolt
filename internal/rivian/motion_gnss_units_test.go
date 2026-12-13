package rivian

import (
	"context"
	"encoding/json"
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
	for _, unit := range []string{"unix_ms", "unix_s", "gps_s", "envelope"} {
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
					g := &DynamicsGNSS{Latitude: *e.Along / 111320, Longitude: 1, SpeedMS: *e.MPH / kphToMi / 3.6}
					if unit == "envelope" {
						g.TimestampMs, g.EnvelopeMs = 7, r.clock.UnixMilli() // field 10 is garbage; the envelope time (ms) is what Rivian's app reads
					} else {
						g.TimestampMs = gnssRawTime(unit, r.clock)
					}
					r.m.applyDynamicsGNSS(context.Background(), replayVehicle, g)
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

// The envelope time wins over field 10, and a bad envelope falls back to field 10.
func TestGnssFixTimeEnvelopeFirst(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	env := now.Add(-2 * time.Second)
	for _, tc := range []struct {
		name string
		g    DynamicsGNSS
		want time.Time
	}{
		{"envelope, garbage field 10", DynamicsGNSS{TimestampMs: 7, EnvelopeMs: env.UnixMilli()}, env},
		{"envelope, seconds field 10", DynamicsGNSS{TimestampMs: env.Unix() + 3, EnvelopeMs: env.UnixMilli()}, env},
		{"no envelope, seconds field 10", DynamicsGNSS{TimestampMs: env.Unix()}, time.Unix(env.Unix(), 0)},
		{"bad envelope, ms field 10", DynamicsGNSS{TimestampMs: env.UnixMilli(), EnvelopeMs: 5}, env},
		{"both garbage", DynamicsGNSS{TimestampMs: 7, EnvelopeMs: 5}, time.Time{}},
	} {
		if got := tc.g.fixTime(now); !got.Equal(tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The envelope timestamp of a gnss subscription frame is read as epoch ms from a JSON number or a quoted integer; null, empty and decimals read as
// none (the fallback to field 10 then applies). Without the read in the subscription the envelope time never reaches the fix.
func TestEnvelopeMsParse(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want int64
	}{
		{`1776985190047`, 1776985190047},
		{`"1776985190047"`, 1776985190047},
		{`null`, 0},
		{``, 0},
		{`""`, 0},
		{`1776985190.047`, 0},
		{`1.776985190047e12`, 0},
		{`"abc"`, 0},
	} {
		if got := envelopeMs(json.RawMessage(tc.raw)); got != tc.want {
			t.Errorf("%q: %d, want %d", tc.raw, got, tc.want)
		}
	}
	// And through the frame shape the subscription decodes.
	var p parallaxNext
	if err := json.Unmarshal([]byte(`{"data":{"parallaxMessages":{"rvm":"dynamics.vehicle.gnss","payload":"x","timestamp":1776985190047}}}`), &p); err != nil {
		t.Fatal(err)
	}
	if got := envelopeMs(p.Data.ParallaxMessages.Timestamp); got != 1776985190047 {
		t.Errorf("frame envelope = %d", got)
	}
}
