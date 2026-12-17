package leaseguard

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// outboundRE matches the ways this codebase makes an outbound HTTP or WebSocket call.
var outboundRE = regexp.MustCompile(`\.Do\((req|r|hreq|httpReq|request)\w*\)|websocket\.Dial\(|http\.(Get|Post|Head|PostForm)\(|\.PostForm\(|http\.NewRequest(WithContext)?\(|\.SendNotification\(|httputil\.ReverseProxy|smtp\.SendMail\(`)

// inventory lists every non-test file that makes outbound calls and what the HA lease guard does about it. A file that is not here fails the
// test: whoever adds an outbound call decides, in review, whether it is gated. "guarded:" values name the metric client label.
var inventory = map[string]string{
	"internal/rivian/live.go":        "guarded:rivian (checkUpstream, via WithUpstreamGate)",
	"internal/rivian/ws_mux.go":      "guarded:rivian (acquireMux calls checkUpstream; open streams cut by watchLease)",
	"internal/push/apns.go":          "guarded:apns (deliver)",
	"internal/push/service.go":       "guarded:webpush (sendOne, via Service.WithLease)",
	"internal/email/resend.go":       "guarded:resend (Send)",
	"internal/email/cloudflare.go":   "guarded:cloudflare (Send; HA lease checked in resend.go before dispatch)",
	"internal/stripebill/client.go":  "guarded:stripe (do)",
	"internal/archive/s3/s3.go":      "guarded:s3 (Put, Delete; reads are not gated)",
	"internal/leaseguard/sources.go": "the guard's own reads of the lease (agents, arbiter)",

	"internal/kratos/client.go":           "not gated: in-cluster identity service, no outside side effect",
	"internal/kratos/public.go":           "not gated: in-cluster identity service, no outside side effect",
	"internal/hydra/client.go":            "not gated: in-cluster identity service, no outside side effect",
	"internal/cfaccess/cfaccess.go":       "not gated: reads Cloudflare Access keys to verify a request",
	"internal/oidc/oidc.go":               "not gated: sign-in token exchange the person is waiting on",
	"internal/oidc/apple.go":              "not gated: sign-in token exchange the person is waiting on",
	"internal/adminhealth/adminhealth.go": "not gated: operator health probes (reads)",
	"internal/api/ready.go":               "not gated: /api/ready's in-cluster Kratos and Hydra health reads; a fenced site must still answer its steering check",
	"internal/preflight/preflight.go":     "not gated: launch pre-flight probes (reads)",
	"internal/preflight/alertrules.go":    "not gated: launch pre-flight probes (reads)",
	"internal/changelog/changelog.go":     "not gated: reads release notes",
	"internal/maps/proxy.go":              "not gated: reverse proxy to the in-cluster routing and tile services, read only, nothing leaves the cluster",
	"internal/maps/valhalla.go":           "not gated: routing lookup, read only",
	"internal/chargers/archive.go":        "not gated: charger data read",
	"internal/geocoding/photon.go":        "not gated: place search read",
	"internal/geocoding/geocoding.go":     "not gated: place search read",
	"internal/elevation/resolver.go":      "not gated: elevation read",
	"internal/weather/weather.go":         "not gated: forecast read",
	"internal/radar/store.go":             "not gated: radar tile read",
	"internal/radar/radar.go":             "not gated: radar tile read",
	"internal/ai/models.go":               "not gated: model list read",
	"internal/ai/gemini.go":               "not gated: user-requested AI call, no stored side effect",
	"internal/ai/openai.go":               "not gated: user-requested AI call, no stored side effect",
	"cmd/rivolt/open_charges.go":          "not gated: operator command, not the server",
}

func TestEveryOutboundCallSiteIsInTheInventory(t *testing.T) {
	root := filepath.Join("..", "..")
	found := map[string]bool{}
	for _, dir := range []string{"internal", "cmd"} {
		_ = filepath.Walk(filepath.Join(root, dir), func(p string, fi os.FileInfo, err error) error {
			if err != nil || fi.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			b, rerr := os.ReadFile(p)
			if rerr != nil || !outboundRE.Match(b) {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			found[filepath.ToSlash(rel)] = true
			return nil
		})
	}
	var missing []string
	for f := range found {
		if _, ok := inventory[f]; !ok {
			missing = append(missing, f)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("outbound calls in files the lease inventory does not know (add each with a decision): %v", missing)
	}
	for f := range inventory {
		if !found[f] {
			t.Errorf("inventory lists %s but it makes no outbound call any more: remove it", f)
		}
	}
}

// Every file marked guarded must really carry the hook.
func TestGuardedFilesCarryTheHook(t *testing.T) {
	for f, v := range inventory {
		if !strings.HasPrefix(v, "guarded:") {
			continue
		}
		b, err := os.ReadFile(filepath.Join("..", "..", f))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "ease") { // lease / Lease / upstreamGate-based
			if !strings.Contains(string(b), "checkUpstream") {
				t.Errorf("%s is marked guarded but mentions no lease hook", f)
			}
		}
	}
}
