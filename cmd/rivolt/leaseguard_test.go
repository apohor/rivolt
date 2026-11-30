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
