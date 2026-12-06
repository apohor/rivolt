package db

import (
	"strings"
	"testing"
	"time"
)

// The cursor's time is written in UTC whatever zone it was read in, so it never carries a "+" that a
// query string would turn into a space.
func TestTimelineCursorStringIsUTC(t *testing.T) {
	for _, zone := range []*time.Location{time.FixedZone("CET", 3600), time.FixedZone("IST", 5*3600+1800)} {
		at := time.Date(2026, 12, 6, 23, 30, 0, 123456000, zone)
		c := TimelineCursor{At: at, Kind: "drive", Key: "0b6f9a4e-3c2d-4e5f-8a9b-0c1d2e3f4a5b"}
		s := c.String()
		if strings.ContainsAny(s, " +") || !strings.HasPrefix(s, at.UTC().Format(time.RFC3339Nano)) {
			t.Fatalf("%s: %q is not UTC", zone, s)
		}
		back, err := ParseTimelineCursor(s)
		if err != nil || !back.At.Equal(at) || back.Kind != c.Kind || back.Key != c.Key {
			t.Fatalf("%s: round trip %+v %v", zone, back, err)
		}
	}
}

// Only the feed's own kinds and keys are accepted; anything else never reaches Postgres.
func TestParseTimelineCursorRefusesForeignKindsAndKeys(t *testing.T) {
	const ts = "2026-12-06T12:00:00Z"
	ok := []string{
		ts + "~signup~0b6f9a4e-3c2d-4e5f-8a9b-0c1d2e3f4a5b",
		ts + "~admin~00000000000000000042",
	}
	for _, s := range ok {
		if _, err := ParseTimelineCursor(s); err != nil {
			t.Fatalf("%q refused: %v", s, err)
		}
	}
	bad := []string{
		ts,
		ts + "~drive",
		ts + "~moon~0b6f9a4e-3c2d-4e5f-8a9b-0c1d2e3f4a5b",
		ts + "~drive~" + strings.Repeat("a", 4000),
		ts + "~drive~\x00",
		ts + "~drive~\xff",
		ts + "~drive~\xc3\x28",
		ts + "~dri\x00ve~00000000000000000042",
		ts + "~admin~42",
		ts + "~drive~0B6F9A4E-3C2D-4E5F-8A9B-0C1D2E3F4A5B",
		"yesterday~drive~00000000000000000042",
	}
	for _, s := range bad {
		if _, err := ParseTimelineCursor(s); err == nil {
			t.Fatalf("%q accepted", s)
		}
	}
}
