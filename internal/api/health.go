package api

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/apohor/rivolt/internal/adminonly"
	"github.com/apohor/rivolt/internal/demo"
	"github.com/apohor/rivolt/internal/flags"
	"github.com/apohor/rivolt/internal/iosapp"
	"github.com/apohor/rivolt/internal/livekeys"
	"github.com/apohor/rivolt/internal/maps"
	"github.com/apohor/rivolt/internal/radar"
	"github.com/apohor/rivolt/internal/settings"
	"github.com/apohor/rivolt/internal/signupgate"
)

// handleHealthz is the kubelet liveness endpoint: synchronous, no
// I/O, no dependency checks. The only failure mode is "the HTTP
// stack itself wedged" — which kubelet should respond to by
// restarting the container. Anything more (DB ping, etc.) belongs
// on /readyz so a transient downstream outage doesn't restart-loop
// every pod.
func handleHealthz() http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	}
}

// mountRootProbes mounts the kubelet probes at the root (no auth: the kubelet sends none).
func mountRootProbes(r chi.Router, d Deps) {
	r.Get("/healthz", handleHealthz())
	r.Get("/readyz", handleReadyz(d.SystemDB)) // system pool: a pre-auth probe of the owner connection
}

// mountProbes is the whole router of a role with no public routes: the root probes, /api/health (its stable alias) and /api/ready.
func mountProbes(r chi.Router, d Deps) {
	mountRootProbes(r, d)
	r.Get("/api/health", handleHealth(d.Version, d.SystemDB, d.LeaseHeld))
	r.Get("/api/ready", handleReady())
}

// draining is set when this pod starts to shut down (the chart's preStop hook, or SIGTERM): /readyz fails from then on, so the pod is out
// of the Service's endpoints whether or not the kubelet has already marked it Terminating.
var draining atomic.Bool

// StartDrain makes /readyz answer 503 from now on. Idempotent.
func StartDrain() { draining.Store(true) }

// designKeysReady, when set, is asked on every /readyz: a pod with no good design-key list (internal/livekeys, source "invalid") is not ready,
// so a roll stalls with the old pods serving instead of new pods serving every key off. It recovers on the poll after the file is fixed.
var designKeysReady atomic.Pointer[func() bool]

// SetDesignKeysReady wires the live design-key store into /readyz. A nil fn removes the check.
func SetDesignKeysReady(fn func() bool) {
	if fn == nil {
		designKeysReady.Store(nil)
		return
	}
	designKeysReady.Store(&fn)
}

// handleReady is GET /api/ready, the load balancer's steering check (infra READY-NOTE.md): 200 whenever this process answers. It makes no
// database, Valkey, Rivian or lease call and reads no state, so it never says 503 because of a replica, a fence or a failed dependency; that
// is /api/health's job (the deep write check). No auth, and never cached by Cloudflare or a browser.
func handleReady() http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	}
}

// handleReadyz is the kubelet readiness endpoint. Pings Postgres
// with a 500ms timeout — every request touches it, so a pod with no
// DB cannot meaningfully serve. Failing here pulls the pod from the
// Service's endpoints (no traffic) but does NOT trigger a restart;
// the pod recovers as soon as Postgres responds again. Keep the
// dep set MINIMAL: each thing added here is a vector for compound
// failure (one flaky dep evicts every pod simultaneously). Today
// it's just Postgres. Redis / Hydra / Rivian gateway are
// intentionally NOT checked — those are degrade-but-still-serve
// dependencies.
func handleReadyz(pool *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if draining.Load() {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("draining\n"))
			return
		}
		if f := designKeysReady.Load(); f != nil && !(*f)() {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("design keys: no good list (the live-keys file is invalid or missing)\n"))
			return
		}
		if pool == nil {
			// No DB wired (single-tenant docker-compose UX). Treat
			// as ready — the binary works without persistence.
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ready (no db)\n"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 500*time.Millisecond)
		defer cancel()
		if err := pool.PingContext(ctx); err != nil {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("postgres ping failed: " + err.Error() + "\n"))
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready\n"))
	}
}

// releaseTagRE matches a deployed release tag: bare or v-prefixed semver
// ("0.34.0", "v0.34.0", "0.34.0-rc.1"). Image tags that name a commit or a
// branch ("sha-6dc87c0", "main", "latest") do not match.
var releaseTagRE = regexp.MustCompile(`^v?\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)

// effectiveVersion picks the version /api/health reports.
//
// The retag flow attaches vX.Y.Z to a main-built image without
// rebuilding, so on prod the binary's compile-time stamp still names the
// main commit the image was built from, and the deployed release tag
// (projected by the chart to /etc/podinfo/image-tag) is the truthful
// answer: a release tag wins. Preview deploys the image by commit
// (image.tag = sha-xxxxxxx), which says less than the stamp the build
// computed (v0.35.0-dev.24+sha-6dc87c0): there the stamp wins. With no
// stamp ("dev": a local build) the podinfo tag, whatever it is, is better
// than nothing; with no podinfo, the stamp.
func effectiveVersion(build, podTag string) string {
	podTag = strings.TrimSpace(podTag)
	switch {
	case podTag == "":
		return build
	case releaseTagRE.MatchString(podTag):
		return podTag
	case build == "" || build == "dev":
		return podTag
	default:
		return build
	}
}

// RunningVersion is the version this pod reports: effectiveVersion of the compile-time stamp and the deployed image tag. The startup log
// line and /api/health use it, so a retagged release logs vX.Y.Z and not the main build's dev stamp.
func RunningVersion(build string) string {
	podTag := ""
	if b, err := os.ReadFile("/etc/podinfo/image-tag"); err == nil {
		podTag = string(b)
	}
	return effectiveVersion(build, podTag)
}

// handleHealth answers 200 while this site's database accepts writes. It answers 503 only when Postgres says it is in recovery
// (pg_is_in_recovery() true, a replica): the Cloudflare load balancer must never send users to a standby whose database is read-only.
// A query that fails or times out does NOT fail the probe (a database blip must not move traffic), and a nil pool skips the check, so
// every caller that used /api/health as a plain liveness alias sees no change on a primary. The answer is cached for a few seconds.
//
// With the lease guard on (Deps.LeaseHeld set) it also answers 503 "lease not held" while this site does not hold the HA lease, so the load
// balancer sends nobody here. /healthz and /readyz are not touched: a fenced pod stays alive and ready and is not restart-looped.
func handleHealth(version string, pool *sql.DB, leaseHeld ...func() bool) http.HandlerFunc {
	effective := RunningVersion(version)
	rec := newRecoveryCheck(pool, 5*time.Second)
	var held func() bool
	if len(leaseHeld) > 0 {
		held = leaseHeld[0]
	}
	return func(w http.ResponseWriter, r *http.Request) {
		status, ok := http.StatusOK, true
		reason := ""
		if rec.inRecovery(r.Context()) {
			status, ok, reason = http.StatusServiceUnavailable, false, "database in recovery (read-only replica)"
		} else if held != nil && !held() {
			status, ok, reason = http.StatusServiceUnavailable, false, "lease not held"
		}
		out := map[string]any{
			"ok":      ok,
			"version": effective,
			"time":    time.Now().UTC().Format(time.RFC3339),
		}
		if !ok {
			out["reason"] = reason
		}
		writeJSON(w, status, out)
	}
}

// recoveryCheck asks Postgres pg_is_in_recovery() at most once per ttl. Only a definite answer is stored: a query that fails keeps the last
// definite answer (a standby known to be in recovery stays 503 through a blip) and, with none yet, answers false (a primary is not failed
// by a blip). The query does not inherit the request's cancellation, so a probe that disconnects cannot poison the shared answer.
type recoveryCheck struct {
	pool  *sql.DB
	ttl   time.Duration
	mu    sync.Mutex
	at    time.Time
	val   bool
	known bool
}

func newRecoveryCheck(pool *sql.DB, ttl time.Duration) *recoveryCheck {
	return &recoveryCheck{pool: pool, ttl: ttl}
}

func (c *recoveryCheck) inRecovery(ctx context.Context) bool {
	if c.pool == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && time.Since(c.at) < c.ttl {
		return c.val
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 500*time.Millisecond)
	defer cancel()
	var rec bool
	if err := c.pool.QueryRowContext(ctx, "select pg_is_in_recovery()").Scan(&rec); err == nil {
		c.val, c.known = rec, true
	}
	c.at = time.Now() // an error is retried after the ttl, not on every probe
	return c.val
}

// handleConfig advertises optional runtime knobs to the SPA. Today
// it returns whether the same-origin map proxies are mounted; the
// SPA uses the paths it returns as base URLs for Valhalla
// (/trace_route, /route) and PMTiles (drive map basemap), falling
// back to a raw chord polyline when no snapping engine is wired.
// Public so the SPA can fetch it without a session.
// configExtras are the optional parts of /api/config that tests and older callers leave out.
type configExtras struct {
	// DEM: the terrain tile route is mounted (RIVOLT_DEM_BASE_URL).
	DEM bool
	// Radar: the radar routes are mounted (RIVOLT_RADAR).
	Radar bool
	// DemoRadar: the signed-out demo's cache-only radar routes are mounted.
	DemoRadar bool
	// HistoryImport: the history import routes are mounted (RIVOLT_HISTORY_IMPORT).
	HistoryImport bool
	// TripShare: the shared trip link routes are mounted (RIVOLT_TRIP_SHARE).
	TripShare bool
	// DesignPreview: the design keys switched on (RIVOLT_DESIGN_PREVIEW, see ParseDesignPreview). A fixed list, for tests and callers without a store.
	DesignPreview []string
	// DesignKeys, when set, is read on every request instead of DesignPreview, so a key turned on or off while the process runs shows at once (internal/livekeys).
	DesignKeys func() []string
}

func (ex configExtras) designKeys() []string {
	if ex.DesignKeys != nil {
		return ex.DesignKeys()
	}
	return ex.DesignPreview
}

func handleConfig(valhallaEnabled, tilesEnabled, aiEnabled, impersonationDisabled bool, flagsStore *flags.Store, settingsMgr *settings.Manager, extras ...configExtras) http.HandlerFunc {
	var ex configExtras
	if len(extras) > 0 {
		ex = extras[0]
	}
	type tilesCfg struct {
		// URL is the full same-origin URL of the served basemap
		// .pmtiles file (empty when not configured). protomaps-leaflet
		// fetches this with byte-range reads.
		URL string `json:"url,omitempty"`
		// ChargersURL is the same-origin URL of the chargers POI
		// .pmtiles archive (built from Geofabrik North America +
		// osmium + tippecanoe -- see apps/tiles/manifests/
		// chargers.yaml in rivolt-infra). Empty when the chargers
		// archive isn't deployed; the SPA then falls back to the
		// basemap pois layer for nearest-charger lookup, which is
		// less accurate (planet build strips POI tags down to
		// name/kind/min_zoom).
		ChargersURL string `json:"chargers_url,omitempty"`
		// DEMURL is the same-origin Terrarium terrain tile template ({z}/{x}/{y}) for the hillshade; empty when the route is not
		// mounted. The client asks only for zooms DEMMinZoom..DEMMaxZoom; a tile the mirror lacks is a 404 and draws no terrain.
		DEMURL string `json:"dem_url,omitempty"`
		// GlyphsURL is the same-origin label glyph template for a MapLibre style's `glyphs`; present with the vector basemap. The fonts are
		// Noto Sans Regular, Medium and Italic, ranges 0-255 and 256-511. There is no sprite: a style must use no icons.
		GlyphsURL  string `json:"glyphs_url,omitempty"`
		DEMMinZoom int    `json:"dem_minzoom,omitempty"`
		DEMMaxZoom int    `json:"dem_maxzoom,omitempty"`
		// RadarURL is the same-origin radar tile template ({z}/{x}/{y}) and RadarFrameURL the endpoint that names the newest frame (and the recent
		// ones); both empty when radar is off, and the clients then hide the radar control. A client asks tiles only for RadarMinZoom..RadarMaxZoom,
		// appends ?t=<frame_unix> to the template, and shows "Radar as of" from the frame (also in the X-Radar-Frame header of every answer).
		RadarURL      string `json:"radar_url,omitempty"`
		RadarFrameURL string `json:"radar_frame_url,omitempty"`
		RadarMinZoom  int    `json:"radar_minzoom,omitempty"`
		RadarMaxZoom  int    `json:"radar_maxzoom,omitempty"`
		// The signed-out demo's radar: the same, for the fixed tile set over the sample trips (cache-only, no account).
		RadarDemoURL      string `json:"radar_demo_url,omitempty"`
		RadarDemoFrameURL string `json:"radar_demo_frame_url,omitempty"`
		RadarDemoMinZoom  int    `json:"radar_demo_minzoom,omitempty"`
		RadarDemoMaxZoom  int    `json:"radar_demo_maxzoom,omitempty"`
	}
	type aiCfg struct {
		// Enabled is true when the install has at least one
		// AI provider configured with a working key+model. The
		// SPA reads it to gate AI-powered features (trip recap,
		// future weekly digest, etc.) so we don't render dead
		// buttons. Snapshot at /api/config request time -- a
		// follow-up Settings save flips this on the next page
		// reload.
		Enabled bool `json:"enabled"`
	}
	type featuresCfg struct {
		// TripPlannerEnabled gates the Plan nav link and route on
		// the SPA. Polled value, so flipping the admin toggle
		// takes effect on next page load (or whenever the SPA
		// re-fetches /api/config).
		TripPlannerEnabled bool `json:"trip_planner_enabled"`
		// LandingEnabled mirrors $RIVOLT_LANDING (default false). The
		// SPA shows the public landing page to signed-out visitors
		// only when true.
		LandingEnabled bool `json:"landing_enabled"`
		// DemoEnabled mirrors demo.Enabled (RIVOLT_DEMO=true on a
		// replay install); false everywhere else, prod included.
		DemoEnabled bool `json:"demo_enabled"`
		// SignupEnabled is false when RIVOLT_SIGNUP_DISABLED=true: the
		// SPA hides "Create an account" and shows /signup as closed.
		SignupEnabled bool `json:"signup_enabled"`
		// DemoOnly is true on the standalone demo (RIVOLT_DEMO_ONLY): the
		// SPA serves only /demo, makes no auth calls, and points every
		// sign-in or sign-up link at AppURL.
		DemoOnly bool `json:"demo_only"`
		// AppURL is the real app's origin (RIVOLT_APP_URL), set only on
		// the standalone demo.
		AppURL string `json:"app_url,omitempty"`
		// IOSAppURL is the App Store or TestFlight link of the iPhone app
		// (RIVOLT_IOS_APP_URL); empty until the app is listed, and every
		// surface that promotes the app stays hidden while it is.
		IOSAppURL string `json:"ios_app_url,omitempty"`
		// EventsEnabled mirrors $RIVOLT_EVENTS (default false): the
		// SPA's track() helper sends nothing unless true.
		EventsEnabled bool `json:"events_enabled"`
		// RivianActions is false where this host cannot talk to Rivian (the
		// stub or replay client, or RIVOLT_RIVIAN_LIVE_FORBIDDEN): the admin
		// site, the demo. The SPA hides the actions that call Rivian (an
		// admin's per-user Sync and Refresh session).
		RivianActions bool `json:"rivian_actions"`
		// AdminOnly is true on the admin deployment (RIVOLT_ADMIN_ONLY): the
		// SPA renders the admin-only shell, since the user routes it would
		// otherwise probe do not exist there.
		AdminOnly bool `json:"admin_only"`
		// HistoryImport: Settings shows Import history and Imports (the routes are mounted).
		HistoryImport bool `json:"history_import"`
		// TripShare: Saved trips offers Share and /s opens a shared trip (the routes are mounted).
		TripShare bool `json:"trip_share"`
		// DesignPreview lists the design keys the client shows its new look for (RIVOLT_DESIGN_PREVIEW; on in preview, off in prod). Always an array; keys are passed through unchecked, a client ignores keys it does not know.
		DesignPreview []string `json:"design_preview"`
		// TermsVersion is the Terms version users accept now (currentTermsVersion), so the sign-up screen can carry which version a ticked box was for.
		TermsVersion string `json:"terms_version"`
	}
	type valhallaCfg struct {
		// Path is the same-origin URL prefix for Valhalla's HTTP
		// API. Empty means the proxy isn't wired and Valhalla
		// shouldn't be offered as an engine option.
		Path string `json:"path,omitempty"`
	}
	type grafanaCfg struct {
		// BaseURL is the operator's Grafana origin (e.g.
		// "https://grafana.rivolt.dev"). Surfaced so the admin user
		// drawer can deep-link to Explore queries scoped to a
		// user_id + time range. Empty hides the links.
		BaseURL string `json:"base_url,omitempty"`
	}
	type gpsCfg struct {
		// MissingPct, StaleSec, JumpCount drive the "Low GPS accuracy"
		// pill on the drive detail page. Surfaced here so the SPA
		// reads them once on boot instead of re-querying per drive.
		MissingPct float64 `json:"missing_pct"`
		StaleSec   int     `json:"stale_sec"`
		JumpCount  int     `json:"jump_count"`
	}
	type bookingCfg struct {
		// AffiliateID is the operator's Booking.com partner ID
		// (aid query param). Empty means we still deep-link to
		// Booking.com search but don't capture any commission.
		// Sourced from RIVOLT_BOOKING_AFFILIATE_ID env.
		AffiliateID string `json:"affiliate_id,omitempty"`
	}
	type impersonationCfg struct {
		// Disabled mirrors $RIVOLT_IMPERSONATION_DISABLED. The
		// server-side ignore of X-Rivolt-Impersonate (see
		// impersonationMW) is the actual enforcement; this just
		// keeps the SPA from offering a "View as" control that
		// would be a no-op.
		Disabled bool `json:"disabled"`
	}
	type cfg struct {
		Valhalla      valhallaCfg      `json:"valhalla"`
		Tiles         tilesCfg         `json:"tiles"`
		AI            aiCfg            `json:"ai"`
		Features      featuresCfg      `json:"features"`
		GPS           gpsCfg           `json:"gps"`
		Grafana       grafanaCfg       `json:"grafana"`
		Booking       bookingCfg       `json:"booking"`
		Impersonation impersonationCfg `json:"impersonation"`
	}
	base := cfg{
		Grafana:       grafanaCfg{BaseURL: strings.TrimRight(os.Getenv("RIVOLT_GRAFANA_BASE_URL"), "/")},
		Booking:       bookingCfg{AffiliateID: strings.TrimSpace(os.Getenv("RIVOLT_BOOKING_AFFILIATE_ID"))},
		Impersonation: impersonationCfg{Disabled: impersonationDisabled},
	}
	if valhallaEnabled {
		base.Valhalla.Path = "/api/maps/valhalla"
	}
	if tilesEnabled {
		base.Tiles.URL = "/api/maps/tiles/us.pmtiles"
		// chargers.pmtiles lives next to us.pmtiles on the same
		// PVC and is served by the same nginx, so its presence is
		// gated on the same flag. If the chargers Job hasn't run
		// yet, the URL still resolves; the SPA's PMTiles client
		// will see a 404 on the file root and gracefully fall back.
		base.Tiles.ChargersURL = "/api/maps/tiles/chargers.pmtiles"
		base.Tiles.GlyphsURL = "/api/maps/glyphs/{fontstack}/{range}.pbf"
	}
	if ex.DEM {
		base.Tiles.DEMURL = "/api/maps/dem/{z}/{x}/{y}.png"
		base.Tiles.DEMMinZoom, base.Tiles.DEMMaxZoom = maps.DEMClientMinZoom, maps.DEMClientMaxZoom
	}
	if ex.Radar {
		base.Tiles.RadarURL = "/api/maps/radar/{z}/{x}/{y}.png"
		base.Tiles.RadarFrameURL = "/api/maps/radar/frame"
		base.Tiles.RadarMinZoom, base.Tiles.RadarMaxZoom = radar.ClientMinZoom, radar.ClientMaxZoom
	}
	if ex.DemoRadar {
		base.Tiles.RadarDemoURL = "/api/demo/radar/{z}/{x}/{y}.png"
		base.Tiles.RadarDemoFrameURL = "/api/demo/radar/frame"
		base.Tiles.RadarDemoMinZoom, base.Tiles.RadarDemoMaxZoom = radar.DemoMinZoom, radar.DemoMaxZoom
	}
	base.AI.Enabled = aiEnabled
	base.Features.EventsEnabled = eventsEnabled()
	base.Features.RivianActions = rivianActionsEnabled()
	base.Features.AdminOnly = adminonly.Enabled(os.Getenv)
	base.Features.HistoryImport = ex.HistoryImport
	base.Features.TripShare = ex.TripShare
	base.Features.DemoEnabled = demo.Enabled()
	base.Features.SignupEnabled = !signupgate.Disabled()
	base.Features.IOSAppURL = iosapp.URL()
	base.Features.LandingEnabled = strings.EqualFold(strings.TrimSpace(os.Getenv("RIVOLT_LANDING")), "true")
	if demo.OnlyEnabled() {
		// The standalone demo has no accounts, AI or landing page, and events only as a visit count;
		// its planner is the static presets.
		base.Features.DemoOnly = true
		base.Features.AppURL = demo.AppURL()
		base.Features.IOSAppURL = ""
		base.Features.SignupEnabled = false
		base.Features.LandingEnabled = false
		base.Features.EventsEnabled = true // the visit counter only (handleDemoVisits)
		base.AI.Enabled = false
	}
	return func(w http.ResponseWriter, _ *http.Request) {
		// The list changes while the process runs; a cache must not keep an old one.
		w.Header().Set("Cache-Control", "no-store")
		c := base
		keys := ex.designKeys()
		c.Features.DesignPreview = append([]string{}, keys...)
		c.Features.TermsVersion = currentTermsVersion
		if ex.Radar && slices.Contains(keys, radar.SmoothKey) {
			c.Tiles.RadarMaxZoom = radar.SmoothMaxZoom
		}
		if flagsStore != nil {
			c.Features.TripPlannerEnabled = flagsStore.TripPlanner().Enabled
		}
		if base.Features.DemoOnly {
			c.Features.TripPlannerEnabled = true // the presets need no flag
		}
		if settingsMgr != nil {
			g := settingsMgr.GPSPublic()
			c.GPS.MissingPct = g.MissingPct
			c.GPS.StaleSec = g.StaleSec
			c.GPS.JumpCount = g.JumpCount
		} else {
			c.GPS.MissingPct = settings.DefaultGPSMissingPct
			c.GPS.StaleSec = settings.DefaultGPSStaleSec
			c.GPS.JumpCount = settings.DefaultGPSJumpCount
		}
		writeJSON(w, http.StatusOK, c)
	}
}

// ParseDesignPreview splits a comma-separated list of design keys (RIVOLT_DESIGN_PREVIEW): spaces are trimmed, empty entries and repeats dropped, order kept. Unknown keys are kept. Empty input gives an empty (non-nil) list.
func ParseDesignPreview(s string) []string { return livekeys.SplitList(s) }
