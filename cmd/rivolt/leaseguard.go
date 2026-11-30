package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/apohor/rivolt/internal/cfaccess"
	"github.com/apohor/rivolt/internal/edgeguard"
	"github.com/apohor/rivolt/internal/leaseguard"
)

// buildLeaseGuard reads the HA lease guard settings. RIVOLT_LEASE_GUARD off (the default) returns a nil guard and wires nothing.
//
//	RIVOLT_LEASE_SITE    lab | cloud (required when the guard is on)
//	RIVOLT_LEASE_AGENTS  lab: comma-separated NUC agent URLs (http://<nuc>:9418/age)
//	RIVOLT_LEASE_URL     cloud: the arbiter's /state URL
//	RIVOLT_LEASE_TOKEN   cloud: the read-only /state token
//
// A mode that is on with a missing or unknown piece is an error: the caller stops the boot, because a guard that silently does nothing is
// worse than no guard.
func buildLeaseGuard(getenv func(string) string, count func(client, result string)) (*leaseguard.Guard, error) {
	mode, err := leaseguard.ParseMode(strings.TrimSpace(getenv("RIVOLT_LEASE_GUARD")))
	if err != nil {
		return nil, err
	}
	if mode == leaseguard.Off {
		return nil, nil
	}
	hc := &http.Client{Timeout: leaseguard.FetchTimeout}
	var src leaseguard.Source
	switch site := strings.TrimSpace(getenv("RIVOLT_LEASE_SITE")); site {
	case "lab":
		var urls []string
		for _, u := range strings.Split(getenv("RIVOLT_LEASE_AGENTS"), ",") {
			if u = strings.TrimSpace(u); u != "" {
				urls = append(urls, u)
			}
		}
		if len(urls) == 0 {
			return nil, errors.New("RIVOLT_LEASE_SITE=lab needs RIVOLT_LEASE_AGENTS")
		}
		src = &leaseguard.LabSource{URLs: urls, Client: hc}
	case "cloud":
		url, tok := strings.TrimSpace(getenv("RIVOLT_LEASE_URL")), strings.TrimSpace(getenv("RIVOLT_LEASE_TOKEN"))
		if url == "" || tok == "" {
			return nil, errors.New("RIVOLT_LEASE_SITE=cloud needs RIVOLT_LEASE_URL and RIVOLT_LEASE_TOKEN")
		}
		src = &leaseguard.CloudSource{URL: url, Token: tok, Client: hc}
	default:
		return nil, fmt.Errorf("RIVOLT_LEASE_SITE=%q (want lab or cloud)", site)
	}
	return leaseguard.New(leaseguard.Options{Mode: mode, Source: src, Count: count})
}

// leaseCheck is the per-client gate handed to an outbound client; nil when the guard is off, so the client keeps its old path.
func leaseCheck(g *leaseguard.Guard, client string) func(context.Context) error {
	if g == nil {
		return nil
	}
	return func(ctx context.Context) error { return g.Check(ctx, client) }
}

// leaseFirstRead reads the lease once so the first request does not see "not held" for a full period. The refresh loop is the registered
// starter "lease_guard".
func leaseFirstRead(ctx context.Context, g *leaseguard.Guard) {
	if g == nil {
		return
	}
	fctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	g.Refresh(fctx)
	cancel()
}

// leaseHeldFunc is what /api/health asks; nil (no lease check at all) unless the guard is in enforce mode. Log mode only counts: a fault in the
// view (agents unreachable, the time before the first answer) must not turn into a 503 that makes the load balancer drop the lab site.
func leaseHeldFunc(g *leaseguard.Guard) func() bool {
	return leaseEnforcedHeld(g)
}

// leaseEnforcedHeld is the "may background work start" read: nil unless the guard is in enforce mode (log mode refuses nothing).
func leaseEnforcedHeld(g *leaseguard.Guard) func() bool {
	if g == nil || g.Mode() != leaseguard.Enforce {
		return nil
	}
	return g.Held
}

// buildEdgeGuard reads the app half of the edge Worker contract. nil (nothing wired) when the lease guard is off.
//
//	RIVOLT_EDGE_ACCESS_TEAM_DOMAIN    Cloudflare Access team domain (the Worker's JWTs are checked against it)
//	RIVOLT_EDGE_ACCESS_AUDS           comma-separated AUD tags of the two origin apps (lab, cloud)
//	RIVOLT_EDGE_ACCESS_SERVICE_TOKENS comma-separated client ids of the Worker's service token
//
// The Worker's visitor-address header is trusted only with a valid JWT for one of those apps and a listed service token. When these
// are unset the header is never trusted (the lease headers still work). A half-set group stops the boot.
func buildEdgeGuard(getenv func(string) string, g *leaseguard.Guard, log *slog.Logger) (*edgeguard.Config, error) {
	if g == nil {
		return nil, nil
	}
	// Every response carries X-Rivolt-Site: the Worker reads an unstamped 401/403 as an Access denial, so a missing or odd value must stop the boot.
	site := strings.TrimSpace(getenv("RIVOLT_LEASE_SITE"))
	if site != "lab" && site != "cloud" {
		return nil, fmt.Errorf("RIVOLT_LEASE_SITE=%q (want lab or cloud)", site)
	}
	cfg := &edgeguard.Config{Site: site}
	team := strings.TrimSpace(getenv("RIVOLT_EDGE_ACCESS_TEAM_DOMAIN"))
	auds := cfaccess.ParseList(getenv("RIVOLT_EDGE_ACCESS_AUDS"))
	toks := cfaccess.ParseList(getenv("RIVOLT_EDGE_ACCESS_SERVICE_TOKENS"))
	if team == "" && len(auds) == 0 && len(toks) == 0 {
		return cfg, nil
	}
	if team == "" || len(auds) == 0 || len(toks) == 0 {
		return nil, errors.New("RIVOLT_EDGE_ACCESS_TEAM_DOMAIN, _AUDS and _SERVICE_TOKENS must be set together")
	}
	var vs []*cfaccess.Verifier
	for _, aud := range auds {
		v, err := cfaccess.New(cfaccess.Config{TeamDomain: team, Aud: aud, ServiceTokens: toks}, log)
		if err != nil {
			return nil, err
		}
		vs = append(vs, v)
	}
	cfg.VerifyOrigin = func(ctx context.Context, jwt string) bool {
		if jwt == "" {
			return false
		}
		for _, v := range vs {
			if who, err := v.Verify(ctx, jwt); err == nil && strings.HasPrefix(who, "svc:") {
				return true
			}
		}
		return false
	}
	return cfg, nil
}
