// Package deployconfig records which RIVOLT_* settings each server process
// started with, so the admin site's Deploy config page shows what every site
// actually runs instead of what the admin pod runs. The values themselves live
// in Git (Helm values in rivolt-infra); this is a read-only view of them.
//
// Only names on the Shown list are recorded with their value. Every other
// RIVOLT_* setting is recorded as set, with no value and no length, so a
// secret never reaches the database: a new setting is hidden until someone
// adds it to Shown on purpose.
package deployconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Keep is how long a report stays: pods restart under new names, and a week
// covers the last release on every site.
const Keep = 7 * 24 * time.Hour

// MaxValue bounds a shown value.
const MaxValue = 200

// Shown lists the settings whose values are recorded: switches, sizes and
// public addresses. Never a key, secret, token, password, DSN or private
// address (TestShownHoldsNoSecrets checks the names).
var Shown = map[string]bool{
	"RIVOLT_SITE": true, "RIVOLT_ROLE": true, "RIVOLT_ADMIN_ONLY": true, "RIVOLT_DEMO": true, "RIVOLT_DEMO_ONLY": true,
	"RIVOLT_LOG_LEVEL": true, "RIVOLT_LOG_FORMAT": true,
	"RIVOLT_DB_MAX_CONNS": true, "RIVOLT_REQUEST_DB_MAX_CONNS": true, "RIVOLT_REDIS_POOL_SIZE": true, "RIVOLT_MEMORY_LIMIT_BYTES": true,
	"RIVOLT_MIGRATE_ON_START": true, "RIVOLT_REPLICA_DIVISOR": true,
	"RIVOLT_PUBLIC_BASE_URL": true, "RIVOLT_BASE_URL": true, "RIVOLT_APP_URL": true,
	"RIVOLT_OTEL_ENABLED": true, "RIVOLT_OTEL_SAMPLE_RATIO": true, "RIVOLT_OTEL_SERVICE_NAME": true,
	"RIVOLT_OIDC_PROVIDERS": true, "RIVOLT_SECURE_COOKIE": true, "RIVOLT_SIGNUP_DISABLED": true,
	"RIVOLT_ADMIN_DISABLED": true, "RIVOLT_IMPERSONATION_DISABLED": true,
	"RIVOLT_BILLING": true, "RIVOLT_BILLING_IOS": true, "RIVOLT_APPLE_IAP_ENV": true, "RIVOLT_IOS_MIN_BUILD": true,
	"RIVOLT_FREE_HISTORY_MONTHS": true, "RIVOLT_SAMPLE_RETENTION_MONTHS": true, "RIVOLT_SAMPLE_THIN_AFTER_DAYS": true, "RIVOLT_SAMPLE_THIN_DRY_RUN": true,
	"RIVOLT_PARALLAX": true, "RIVOLT_PARALLAX_CAPTURE": true, "RIVOLT_PARALLAX_DRIVE_DYNAMICS": true, "RIVOLT_PARALLAX_GPS": true,
	"RIVOLT_LEASE_GUARD": true, "RIVOLT_LEASE_SITE": true, "RIVOLT_ACQUIRE_ON_REQUEST": true, "RIVOLT_OWNER_DISCOVERY": true,
	"RIVOLT_FAST_TAKEOVER": true, "RIVOLT_TAKEOVER_LIMIT": true, "RIVOLT_TAKEOVER_FLEET_RPS": true, "RIVOLT_TAKEOVER_LOCAL_RPS": true,
	"RIVOLT_PERMIT_ENFORCE": true, "RIVOLT_RIVIAN_PERMIT": true, "RIVOLT_RIVIAN_SESSION_DAYS": true,
	"RIVOLT_TRIP_SHARE": true, "RIVOLT_RADAR": true, "RIVOLT_EVENTS": true, "RIVOLT_SERVER_EVENTS": true, "RIVOLT_FORWARD": true,
	"RIVOLT_HISTORY_IMPORT": true, "RIVOLT_APNS_LIVE": true,
}

// Var is one setting. Value is nil for a setting that is set but not shown.
type Var struct {
	Name  string  `json:"name"`
	Value *string `json:"value,omitempty"`
}

// serviceLink matches the variables Kubernetes adds for a Service named
// rivolt (RIVOLT_SERVICE_HOST, RIVOLT_PORT_8080_TCP_ADDR, ...): not settings.
var serviceLink = regexp.MustCompile(`^RIVOLT_(SERVICE_(HOST|PORT)|PORT)(_|$)`)

// Collect reads the RIVOLT_* settings from environ (os.Environ's form),
// sorted by name. An empty value is left out, as the code reads it as unset.
func Collect(environ []string) []Var {
	seen := map[string]bool{}
	var out []Var
	for _, kv := range environ {
		name, val, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(name, "RIVOLT_") || serviceLink.MatchString(name) || seen[name] || strings.TrimSpace(val) == "" {
			continue
		}
		seen[name] = true
		v := Var{Name: name}
		if Shown[name] && !hidden(val) {
			s := val
			if len(s) > MaxValue {
				s = s[:MaxValue] + "…"
			}
			v.Value = &s
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// safeValue is what a shown value may contain: letters, digits and . _ - : /
// , = + only. Anything else (@ for userinfo, ? and # for query tokens, %,
// spaces, control characters) hides the value, whatever its name.
var safeValue = regexp.MustCompile(`^[A-Za-z0-9._:/,=+-]*$`)

// hidden reports a value that is not shown even when its name is on Shown:
// characters outside safeValue, or a URL that doesn't parse or carries a
// user, a query, a fragment or a path other than "/".
func hidden(v string) bool {
	if !safeValue.MatchString(v) {
		return true
	}
	if strings.Contains(v, "://") {
		// A shown URL is an origin: a path could carry a token as well as a query could.
		u, err := url.Parse(v)
		return err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || u.Opaque != ""
	}
	return false
}

// Report is what one process records when it starts.
type Report struct {
	Pod       string    `json:"pod"`
	Site      string    `json:"site"`
	Role      string    `json:"role"`
	Version   string    `json:"version"`
	AdminOnly bool      `json:"admin_only"`
	Demo      bool      `json:"demo"`
	StartedAt time.Time `json:"started_at"`
	Vars      []Var     `json:"vars"`
}

// Write records r (replacing an earlier report from the same pod name) and
// drops reports older than Keep, in one transaction.
func Write(ctx context.Context, d *sql.DB, r Report) error {
	vars, err := json.Marshal(r.Vars)
	if err != nil {
		return fmt.Errorf("deploy config: encode: %w", err)
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("deploy config: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO deploy_config_reports (pod, site, role, version, admin_only, demo, vars, started_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now())
		ON CONFLICT (pod) DO UPDATE SET site = EXCLUDED.site, role = EXCLUDED.role, version = EXCLUDED.version,
			admin_only = EXCLUDED.admin_only, demo = EXCLUDED.demo, vars = EXCLUDED.vars, started_at = EXCLUDED.started_at`,
		r.Pod, r.Site, r.Role, r.Version, r.AdminOnly, r.Demo, vars); err != nil {
		return fmt.Errorf("deploy config: write: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM deploy_config_reports WHERE started_at < now() - make_interval(secs => $1)`, Keep.Seconds()); err != nil {
		return fmt.Errorf("deploy config: prune: %w", err)
	}
	return tx.Commit()
}

// MaxReports bounds what Latest returns.
const MaxReports = 200

// Latest returns the reports younger than Keep, newest first.
func Latest(ctx context.Context, d *sql.DB) ([]Report, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT pod, site, role, version, admin_only, demo, started_at, vars FROM deploy_config_reports
		WHERE started_at >= now() - make_interval(secs => $1)
		ORDER BY started_at DESC, pod LIMIT $2`, Keep.Seconds(), MaxReports)
	if err != nil {
		return nil, fmt.Errorf("deploy config: read: %w", err)
	}
	defer rows.Close()
	out := []Report{}
	for rows.Next() {
		var r Report
		var vars []byte
		if err := rows.Scan(&r.Pod, &r.Site, &r.Role, &r.Version, &r.AdminOnly, &r.Demo, &r.StartedAt, &vars); err != nil {
			return nil, fmt.Errorf("deploy config: scan: %w", err)
		}
		if err := json.Unmarshal(vars, &r.Vars); err != nil {
			return nil, fmt.Errorf("deploy config: decode %s: %w", r.Pod, err)
		}
		r.StartedAt = r.StartedAt.UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}
