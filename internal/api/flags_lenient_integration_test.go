//go:build integration

package api

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/flags"
)

// The kill switch, trip planner, signup cap and AI cap no longer stall the
// flag refresh when a row doesn't decode. A bad kill switch keeps the last
// value this pod read (paused stays paused, running stays running); a bad
// planner reads off, a bad signup cap blocks signups, a bad AI cap is no cap;
// and the other flags still refresh in the same pass.
func TestFlagsOperatorFlagsReadLeniently(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	put := func(name, v string) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, `INSERT INTO flags (name, value, updated_by) VALUES ($1, $2::jsonb, 'psql') ON CONFLICT (name) DO UPDATE SET value = EXCLUDED.value`, name, v); err != nil {
			t.Fatal(err)
		}
	}
	// A store that opens on a bad kill switch has no last value: not paused.
	put(flags.KillSwitchName, `{"paused":"yes"}`)
	put(flags.TripPlannerEnabledName, `{"enabled":true}`)
	fs, err := flags.OpenStore(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fs.KillSwitch().Paused || !fs.TripPlanner().Enabled {
		t.Fatalf("open: kill %+v planner %+v", fs.KillSwitch(), fs.TripPlanner())
	}

	// refresh runs after every registry write; each write flips DCFC so the
	// test can see the pass happened.
	dcfc, ver := false, time.Time{}
	pass := func() {
		t.Helper()
		dcfc = !dcfc
		v := json.RawMessage(`{"all":false}`)
		if dcfc {
			v = json.RawMessage(`{"all":true}`)
		}
		at, err := fs.SetIfUnchanged(ctx, flags.DCFCAutoNetworkName, v, "test", ver, 0)
		if err != nil {
			t.Fatal(err)
		}
		ver = at
		if fs.DCFCAutoNetwork().All != dcfc {
			t.Fatal("the refresh stalled")
		}
	}

	// Paused, then a typo: stays paused.
	put(flags.KillSwitchName, `{"paused":true,"reason":"storm"}`)
	pass()
	if !fs.KillSwitch().Paused {
		t.Fatal("a good paused row must pause")
	}
	put(flags.KillSwitchName, `{"paused":"no"}`)
	pass()
	if k := fs.KillSwitch(); !k.Paused || k.Reason != "storm" {
		t.Fatalf("a bad kill switch must keep the last value (paused): %+v", k)
	}
	// Running, then a typo: stays running.
	put(flags.KillSwitchName, `{"paused":false}`)
	pass()
	put(flags.KillSwitchName, `{"paused":1}`)
	pass()
	if fs.KillSwitch().Paused {
		t.Fatal("a bad kill switch must keep the last value (running)")
	}

	// Good values first, so a fallback is visible.
	put(flags.SignupCapName, `{"limit":40}`)
	put(flags.AICallCapName, `{"daily_limit":25}`)
	pass()
	if !fs.TripPlanner().Enabled || fs.SignupCap().Limit != 40 || fs.AICallCap().DailyLimit != 25 {
		t.Fatalf("good rows: planner %+v signup %+v ai %+v", fs.TripPlanner(), fs.SignupCap(), fs.AICallCap())
	}
	put(flags.TripPlannerEnabledName, `{"enabled":"yes"}`)
	put(flags.SignupCapName, `{"limit":"40"}`)
	put(flags.AICallCapName, `{"daily_limit":"25"}`)
	pass()
	if fs.TripPlanner().Enabled || fs.SignupCap().Limit != 0 || fs.AICallCap().DailyLimit != 0 {
		t.Fatalf("bad rows read safe: planner %+v signup %+v ai %+v", fs.TripPlanner(), fs.SignupCap(), fs.AICallCap())
	}
}
