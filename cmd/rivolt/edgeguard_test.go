package main

import (
	"context"
	"testing"
)

func TestBuildEdgeGuard(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if c, err := buildEdgeGuard(env(nil), nil, nil); c != nil || err != nil {
		t.Fatalf("guard off must wire nothing: %v %v", c, err)
	}
	g, err := buildLeaseGuard(env(map[string]string{"RIVOLT_LEASE_GUARD": "log", "RIVOLT_LEASE_SITE": "cloud", "RIVOLT_LEASE_URL": "http://x", "RIVOLT_LEASE_TOKEN": "t"}), nil)
	if err != nil || g == nil {
		t.Fatal(err)
	}
	// Guard on, no Access settings: lease headers only; the visitor header is never trusted.
	c, err := buildEdgeGuard(env(map[string]string{"RIVOLT_LEASE_SITE": "cloud"}), g, nil)
	if err != nil || c == nil || c.Site != "cloud" || c.VerifyOrigin != nil {
		t.Fatalf("no access config: %+v %v", c, err)
	}
	for _, bad := range []string{"", "Cloud", "nuc", "lab,cloud"} {
		if _, err := buildEdgeGuard(env(map[string]string{"RIVOLT_LEASE_SITE": bad}), g, nil); err == nil {
			t.Errorf("RIVOLT_LEASE_SITE=%q accepted", bad)
		}
	}
	// A half-set group stops the boot.
	if _, err := buildEdgeGuard(env(map[string]string{"RIVOLT_LEASE_SITE": "cloud", "RIVOLT_EDGE_ACCESS_AUDS": "a,b"}), g, nil); err == nil {
		t.Error("half-set access config accepted")
	}
	// Complete: a verifier exists and refuses an empty or forged JWT without a network call.
	full := map[string]string{"RIVOLT_LEASE_SITE": "lab", "RIVOLT_EDGE_ACCESS_TEAM_DOMAIN": "team-x", "RIVOLT_EDGE_ACCESS_AUDS": "a,b", "RIVOLT_EDGE_ACCESS_SERVICE_TOKENS": "id.access"}
	c, err = buildEdgeGuard(env(full), g, nil)
	if err != nil || c.VerifyOrigin == nil {
		t.Fatalf("full config: %v", err)
	}
	if c.VerifyOrigin(context.Background(), "") || c.VerifyOrigin(context.Background(), "not.a.jwt") {
		t.Error("empty or malformed JWT verified")
	}
}
