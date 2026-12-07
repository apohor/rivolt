package deployconfig

import (
	"regexp"
	"strings"
	"testing"
)

var publicURLs = map[string]bool{"RIVOLT_PUBLIC_BASE_URL": true, "RIVOLT_BASE_URL": true, "RIVOLT_APP_URL": true}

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
		// A URL setting can point at a private service with a token in it: only the public origins are shown.
		if strings.HasSuffix(n, "_URL") && !publicURLs[n] {
			t.Errorf("%s: only the public origins (%v) may be shown among the URLs", n, publicURLs)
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
		"RIVOLT_SERVICE_HOST=10.0.0.1", "RIVOLT_SERVICE_PORT=8080", "RIVOLT_SERVICE_PORT_HTTP=8080", // Kubernetes service links
		"RIVOLT_PORT=tcp://10.0.0.1:8080", "RIVOLT_PORT_8080_TCP_ADDR=10.0.0.1",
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

// A shown name whose value carries anything that could be a credential is
// recorded without its value.
func TestCollectHidesCredentialShapes(t *testing.T) {
	for _, v := range []string{
		"https://u:p%zz@h",            // userinfo that doesn't parse
		"https://rivolt.dev\x01",      // control character
		"https://rivolt.dev\x7f",      // DEL
		"https://u:p@[::1",            // userinfo, broken host
		"https://u:p@host/%zz",        // userinfo, broken path
		"u:p@host",                    // userinfo, no scheme
		"a,https://u:p@x",             // userinfo inside a list
		"https://rivolt.dev/?token=s", // query token
		"https://rivolt.dev/#access_token=s",
		"https://rivolt.dev/x?y",
		"has space",
		"tab\there",
		"100%",
		"https://u@rivolt.dev",
		"https://h:x:1/a",                    // only safe characters, but no valid URL
		"rivolt.dev?token=s",                 // a query with no scheme
		"https://hooks.example/T0/B1/abcdef", // a token in the path
		"https://rivolt.dev/a",
	} {
		got := Collect([]string{"RIVOLT_BASE_URL=" + v})
		if len(got) != 1 || got[0].Value != nil {
			t.Errorf("%q was shown: %+v", v, got)
		}
	}
	for _, v := range []string{"https://rivolt.dev", "https://admin.rivolt.dev/", "http://localhost:8080", "lab", "0.25", "a,b", "k=v"} {
		got := Collect([]string{"RIVOLT_BASE_URL=" + v})
		if len(got) != 1 || got[0].Value == nil || *got[0].Value != v {
			t.Errorf("%q was hidden: %+v", v, got)
		}
	}
}
