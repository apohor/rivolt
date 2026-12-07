package deployconfig

import (
	"regexp"
	"strings"
	"testing"
)

// A secret-looking name can never be put on Shown.
func TestShownHoldsNoSecrets(t *testing.T) {
	secret := regexp.MustCompile(`KEY|SECRET|TOKEN|PASSWORD|PASS\b|DSN|DATABASE|KEK|HMAC|PRIVATE|COOKIE_SECRET|CREDENTIAL|USERNAME|ADDR|EMAILS?$|ACCOUNTS|USERS|AUD`)
	for n := range Shown {
		if !strings.HasPrefix(n, "RIVOLT_") {
			t.Errorf("%s: Shown holds RIVOLT_* names only", n)
		}
		if secret.MatchString(strings.TrimPrefix(n, "RIVOLT_")) {
			t.Errorf("%s looks like a secret or a private list and must not be shown", n)
		}
	}
}

func TestCollect(t *testing.T) {
	long := strings.Repeat("x", MaxValue+5)
	got := Collect([]string{
		"RIVOLT_SITE=lab",
		"RIVOLT_STRIPE_SECRET_KEY=sk_live_abc",
		"RIVOLT_REDIS_PASSWORD=hunter2",
		"RIVOLT_NOT_LISTED_YET=whatever",
		"RIVOLT_LOG_LEVEL=",                      // empty: unset
		"RIVOLT_BASE_URL=https://u:p@rivolt.dev", // shown name, but it carries credentials
		"RIVOLT_PUBLIC_BASE_URL=" + long,
		"RIVOLT_SITE=cloud", // a repeat: the first one counts, as in os.Getenv
		"HOME=/root",
		"RIVOLT_ROLE=api",
	})
	type row struct {
		name  string
		value string
		shown bool
	}
	want := []row{
		{"RIVOLT_BASE_URL", "", false},
		{"RIVOLT_NOT_LISTED_YET", "", false},
		{"RIVOLT_PUBLIC_BASE_URL", long[:MaxValue] + "…", true},
		{"RIVOLT_REDIS_PASSWORD", "", false},
		{"RIVOLT_ROLE", "api", true},
		{"RIVOLT_SITE", "lab", true},
		{"RIVOLT_STRIPE_SECRET_KEY", "", false},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d vars, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.Name != w.name || (g.Value != nil) != w.shown || (w.shown && *g.Value != w.value) {
			t.Errorf("%d: got %s=%v, want %+v", i, g.Name, g.Value, w)
		}
	}
	for _, g := range got {
		if g.Value != nil && (strings.Contains(*g.Value, "sk_live") || strings.Contains(*g.Value, "hunter2") || strings.Contains(*g.Value, "u:p@")) {
			t.Fatalf("a secret was recorded: %s", g.Name)
		}
	}
}
