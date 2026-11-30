package main

import "testing"

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestBuildLeaseGuard(t *testing.T) {
	for _, c := range []struct {
		name string
		env  map[string]string
		nil_ bool
		err  bool
	}{
		{"unset is off", nil, true, false},
		{"explicit off", map[string]string{"RIVOLT_LEASE_GUARD": "off"}, true, false},
		{"typo is an error", map[string]string{"RIVOLT_LEASE_GUARD": "enforc"}, false, true},
		{"on without a site", map[string]string{"RIVOLT_LEASE_GUARD": "log"}, false, true},
		{"lab without agents", map[string]string{"RIVOLT_LEASE_GUARD": "log", "RIVOLT_LEASE_SITE": "lab"}, false, true},
		{"cloud without token", map[string]string{"RIVOLT_LEASE_GUARD": "enforce", "RIVOLT_LEASE_SITE": "cloud", "RIVOLT_LEASE_URL": "https://x/state"}, false, true},
		{"lab ok", map[string]string{"RIVOLT_LEASE_GUARD": "log", "RIVOLT_LEASE_SITE": "lab", "RIVOLT_LEASE_AGENTS": "http://a:9418/age, http://b:9418/age"}, false, false},
		{"cloud ok", map[string]string{"RIVOLT_LEASE_GUARD": "enforce", "RIVOLT_LEASE_SITE": "cloud", "RIVOLT_LEASE_URL": "https://x/state", "RIVOLT_LEASE_TOKEN": "t"}, false, false},
	} {
		g, err := buildLeaseGuard(env(c.env), nil)
		if (err != nil) != c.err || (err == nil && (g == nil) != c.nil_) {
			t.Errorf("%s: guard nil=%v err=%v", c.name, g == nil, err)
		}
	}
	if leaseCheck(nil, "stripe") != nil {
		t.Error("off guard must give no check")
	}
}

// Log mode only counts: /api/health must not read the guard, or a fault in the view would 503 the lab site during the observe-only step.
func TestHealthReadsTheGuardOnlyInEnforceMode(t *testing.T) {
	cloud := func(mode string) map[string]string {
		return map[string]string{"RIVOLT_LEASE_GUARD": mode, "RIVOLT_LEASE_SITE": "cloud", "RIVOLT_LEASE_URL": "https://x/state", "RIVOLT_LEASE_TOKEN": "t"}
	}
	logG, err := buildLeaseGuard(env(cloud("log")), nil)
	if err != nil {
		t.Fatal(err)
	}
	if leaseHeldFunc(logG) != nil {
		t.Error("log mode wired /api/health to the guard")
	}
	enfG, err := buildLeaseGuard(env(cloud("enforce")), nil)
	if err != nil {
		t.Fatal(err)
	}
	if leaseHeldFunc(enfG) == nil {
		t.Error("enforce mode must wire /api/health to the guard")
	}
	if leaseHeldFunc(nil) != nil {
		t.Error("off guard must give no health check")
	}
}
