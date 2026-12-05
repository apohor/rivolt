// Package db owns the Rivolt Postgres connection pool, the shared
// migration runner, and a handful of identity helpers used by every
// store.
//
// # Identity model
//
// A Rivolt user is identified by a username — sourced from an OIDC
// IdP for any real deployment, or hard-wired to "local" for the
// legacy single-tenant docker-compose UX. The stable user_id is a
// deterministic UUIDv5 over the lowercased username, so the same
// login always resolves to the same tenant across restarts,
// exports and future federated installs.
//
// There is no default user. Stores expect a concrete user_id from
// an authenticated request context; unauthenticated writes are a
// bug, not a fallback.
//
// Runtime model
//
//   - One pgx pool per process. main opens it, hands *sql.DB to
//     every store. Stores never dial Postgres themselves.
//   - pgx is used through the database/sql stdlib adapter
//     (github.com/jackc/pgx/v5/stdlib) so store code keeps using
//     the stdlib *sql.DB API. The only Postgres-specific wart is
//     placeholder style — we keep `?` in SQL strings and rewrite
//     to `$1,$2,…` via Rebind at call time.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib" // database/sql driver registration
)

// userNamespace is the fixed UUID namespace used to hash usernames
// into stable v5 UUIDs. Changing this constant would re-key every
// user in every install, so don't — it's a published contract.
var userNamespace = uuid.MustParse("6b1f4c3e-6f4d-4f8a-9a7a-1d6d4b0a7a11")

// UserIDFor returns the stable v5 UUID for a username. Case-folded
// and whitespace-trimmed so "Alice", "alice" and " alice " all land
// on the same user — usernames are display-y, IDs are identity.
//
// Being deterministic means the same username produces the same
// UUID across every Rivolt install, which makes exports, imports
// and data migrations trivial: there is no lookup step.
func UserIDFor(username string) uuid.UUID {
	u := strings.ToLower(strings.TrimSpace(username))
	return uuid.NewSHA1(userNamespace, []byte(u))
}

// Open dials Postgres and returns a ready-to-use *sql.DB with every
// embedded migration applied. Safe to call once per process;
// subsequent callers should reuse the returned handle.
//
// No user is seeded — EnsureUser is called by the auth layer on a
// successful login / token validation instead. That keeps Open free
// of any identity concerns so it stays trivially testable.
//
// dsn accepts any DSN pgx understands — most commonly
// `postgres://user:pass@host:5432/dbname?sslmode=disable`.
func Open(ctx context.Context, dsn string) (*sql.DB, error) {
	d, err := OpenNoMigrate(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err := Migrate(ctx, d); err != nil {
		_ = d.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return d, nil
}

// The system pool's default size per process depends on what else serves requests.
//
// With the request pool off (RIVOLT_REQUEST_DATABASE_URL unset: every self-hosted install, preview
// and prod until row-level security stage 3), the system pool is the only pool and serves every
// request as well as the background work, so it keeps today's 20 (prod's 7-day peak was 53
// connections across 2 pods, about 26 each). With the request pool on, requests run on their own
// pool (10) and the system pool serves only sweeps, the monitor's writes and migrations, so 10 is
// enough: (replicas + a surge pod) x (10 + 10) stays inside max_connections.
// PoolIdleTimeout closes a pooled connection that has sat idle this long, in both pools, so a quiet
// pod gives its connections back and only connections in use count against max_connections
// (DB connection budget, DA Oct 30). The pools reopen on demand.
const PoolIdleTimeout = 2 * time.Minute

const (
	DefaultSystemMaxConnsRequestPoolOff = 20
	DefaultSystemMaxConnsRequestPoolOn  = 10
)

// SystemPoolSize is the system pool's size and why: RIVOLT_DB_MAX_CONNS (1 to 100) when set to a
// valid value, else the default for the mode (see above).
func SystemPoolSize(getenv func(string) string) (n int, reason string) {
	if v, err := strconv.Atoi(strings.TrimSpace(getenv("RIVOLT_DB_MAX_CONNS"))); err == nil && v >= 1 && v <= 100 {
		return v, "RIVOLT_DB_MAX_CONNS"
	}
	if strings.TrimSpace(getenv("RIVOLT_REQUEST_DATABASE_URL")) != "" {
		return DefaultSystemMaxConnsRequestPoolOn, "default with the request pool on"
	}
	return DefaultSystemMaxConnsRequestPoolOff, "default with the request pool off (the system pool serves requests too)"
}

// OpenNoMigrate connects and pings but never changes the schema. Repair
// and maintenance commands use it: a binary newer than the database must
// not apply pending migrations as a side effect.
func OpenNoMigrate(ctx context.Context, dsn string) (*sql.DB, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, fmt.Errorf("DATABASE_URL is empty")
	}
	d, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open pgx: %w", err)
	}
	// Modest pool, sized per pod (SystemPoolMaxConns): (replicas + a surge pod) x this, plus
	// each pod's request pool and everything else, stays under max_connections.
	n, _ := SystemPoolSize(os.Getenv)
	d.SetMaxOpenConns(n)
	d.SetMaxIdleConns(min(5, n))
	d.SetConnMaxIdleTime(PoolIdleTimeout)
	if err := d.PingContext(ctx); err != nil {
		_ = d.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return d, nil
}

// EnsureUser upserts the user row for a username and returns the
// stable UUID. Idempotent — safe to call on every boot (for the
// static operator credential) and on every sign-in (for future
// real auth) without coordination.
//
// Returns an error if username is empty; the all-zero UUID would
// otherwise act as a silent multi-tenant footgun.
func EnsureUser(ctx context.Context, d *sql.DB, username string) (uuid.UUID, error) {
	return EnsureUserFull(ctx, d, username, "", "")
}

// EnsureUserFull is EnsureUserVerified for callers that cannot vouch
// for the email: it never promotes the bootstrap admin.
func EnsureUserFull(ctx context.Context, d *sql.DB, username, email, displayName string) (uuid.UUID, error) {
	return EnsureUserVerified(ctx, d, username, email, displayName, false)
}

// EnsureUserVerified is EnsureUser plus optional email and display_name
// columns. OIDC sign-in uses this so the user row reflects what the
// IdP knows (display_name in particular is what the UI surfaces in
// the account menu). Empty values are not written — a later sign-in
// that does carry them will fill the columns in, but a sign-in that
// doesn't (e.g. an IdP misconfigured to omit `name`) won't blank
// out a previously-good value.
//
// Admin promotion: on first-ever insert (table empty) the
// 0015_users_role bootstrap trigger flips role to 'admin'. After
// that, RIVOLT_BOOTSTRAP_ADMIN_EMAIL — if set — promotes any user
// whose email matches it to admin on every sign-in. This makes it
// safe to set the env up-front: an IdP user with that email always
// becomes admin without any seed-time coordination.
func EnsureUserVerified(ctx context.Context, d *sql.DB, username, email, displayName string, emailVerified bool) (uuid.UUID, error) {
	u := strings.ToLower(strings.TrimSpace(username))
	if u == "" {
		return uuid.Nil, fmt.Errorf("username is required")
	}
	id := UserIDFor(u)
	// COALESCE(NULLIF(EXCLUDED.x, ''), users.x) keeps an existing
	// non-empty value when the new sign-in supplies "". The empty-
	// string-as-null normalisation is in the application layer
	// because the column itself allows NULL.
	// email_verified follows the address: a sign-in that carries the
	// same address keeps/raises the flag; a different address replaces
	// the email and takes the new sign-in's verification state, so a
	// verified flag can never outlive the address it vouched for.
	// Mail (the monthly statement) is sent only to a verified address.
	trimmed := strings.TrimSpace(email)
	src, tagged := signupInfo(ctx)
	var inserted bool
	err := d.QueryRowContext(ctx, `
		INSERT INTO users (id, username, email, display_name, email_verified, signup_client, signup_source)
		VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), $5 AND $3 <> '', $6, $7)
		ON CONFLICT (id) DO UPDATE SET
			username     = EXCLUDED.username,
			email        = COALESCE(NULLIF(EXCLUDED.email, ''),        users.email),
			display_name = COALESCE(NULLIF(EXCLUDED.display_name, ''), users.display_name),
			email_verified = CASE
				WHEN NULLIF(EXCLUDED.email, '') IS NULL THEN users.email_verified
				WHEN lower(EXCLUDED.email) = lower(COALESCE(users.email, '')) THEN users.email_verified OR EXCLUDED.email_verified
				ELSE EXCLUDED.email_verified
			END
		RETURNING (xmax = 0)
	`, id, u, trimmed, strings.TrimSpace(displayName), emailVerified, src.Client, src.Source).Scan(&inserted)
	if err != nil {
		return uuid.Nil, err
	}
	if inserted {
		// A brand-new account (the upsert inserted rather than updated).
		RecordServerEvent(ctx, d, id, EventSignupComplete, map[string]any{"method": signupMethod(ctx)})
		if tagged {
			observeSignup(ctx, id, src)
		}
	}
	// Env-driven admin promotion: idempotent UPDATE that no-ops
	// when the user is already admin or when the email doesn't
	// match. Done outside the upsert so the bootstrap trigger
	// (which runs only on INSERT) stays the source of truth for
	// "first user becomes admin".
	if bootstrapEmail := strings.ToLower(strings.TrimSpace(os.Getenv("RIVOLT_BOOTSTRAP_ADMIN_EMAIL"))); bootstrapEmail != "" {
		em := strings.ToLower(strings.TrimSpace(email))
		// Only a VERIFIED email may match: an address an IdP merely
		// asserts must never grant admin.
		if emailVerified && em != "" && em == bootstrapEmail {
			if _, err := d.ExecContext(ctx,
				`UPDATE users SET role = 'admin' WHERE id = $1 AND role <> 'admin'`,
				id,
			); err != nil {
				return uuid.Nil, fmt.Errorf("promote bootstrap admin: %w", err)
			}
		}
	}
	return id, nil
}

// RoleFor returns the role for a user UUID ("user" or "admin").
// Returns the empty string for an unknown UUID; callers treat
// that as "not authorized" rather than as an error.
func RoleFor(ctx context.Context, d *sql.DB, uid uuid.UUID) (string, error) {
	if d == nil || uid == uuid.Nil {
		return "", nil
	}
	var role string
	err := d.QueryRowContext(ctx,
		`SELECT role FROM users WHERE id = $1`, uid,
	).Scan(&role)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return role, nil
}

// SetRole updates the role on an existing user row. Used by the
// admin endpoint POST /api/admin/users/:id/role. Refuses to set
// anything other than 'user' / 'admin'; the CHECK constraint in
// 0015_users_role would catch it anyway, this just gives a
// friendlier error.
func SetRole(ctx context.Context, d *sql.DB, uid uuid.UUID, role string) error {
	r := strings.ToLower(strings.TrimSpace(role))
	switch r {
	case "user", "admin":
	default:
		return fmt.Errorf("invalid role %q", role)
	}
	if _, err := d.ExecContext(ctx,
		`UPDATE users SET role = $1 WHERE id = $2`, r, uid,
	); err != nil {
		return err
	}
	return nil
}

// CountAdmins returns the number of users with role='admin'. Used
// by the admin endpoint to refuse demoting / deleting the last
// admin (which would lock the install out of /api/admin/*).
func CountAdmins(ctx context.Context, d *sql.DB) (int, error) {
	if d == nil {
		return 0, nil
	}
	var n int
	if err := d.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users WHERE role = 'admin'`,
	).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// CountUsers returns the total number of user rows. Used by the
// signup-cap gate in the OIDC callback and the admin UI's
// "N of M seats used" indicator.
func CountUsers(ctx context.Context, d *sql.DB) (int, error) {
	if d == nil {
		return 0, nil
	}
	var n int
	if err := d.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users`,
	).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// UserExistsByUsername reports whether a row already exists for the
// given identity key (post-normalisation). Cap-guard reads this to
// exempt returning users from the limit.
func UserExistsByUsername(ctx context.Context, d *sql.DB, username string) (bool, error) {
	u := strings.ToLower(strings.TrimSpace(username))
	if d == nil || u == "" {
		return false, nil
	}
	id := UserIDFor(u)
	var exists bool
	if err := d.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE id = $1)`, id,
	).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

// ErrUserExists is returned by CreateUser when the username is
// already taken. Distinguished from a generic insert error so the
// admin endpoint can surface a clean 409 instead of a 500.
var ErrUserExists = fmt.Errorf("user already exists")

// IsDisabled reports whether the user has been marked disabled by
// an admin. Used by the auth middleware to refuse to honor a
// session cookie / OIDC sub for a disabled row, and by the admin
// endpoint to short-circuit role/delete operations against
// already-disabled users.
//
// Returns (false, nil) for an unknown UUID — callers handling that
// path are already treating it as "no row, no privileges", so
// surfacing a sentinel error here would just bloat the call sites.
func IsDisabled(ctx context.Context, d *sql.DB, uid uuid.UUID) (bool, error) {
	if d == nil || uid == uuid.Nil {
		return false, nil
	}
	var disabled bool
	err := d.QueryRowContext(ctx,
		`SELECT disabled FROM users WHERE id = $1`, uid,
	).Scan(&disabled)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return disabled, nil
}

// SetDisabled flips the disabled flag. The admin endpoint enforces
// the "can't disable the last admin / yourself" guards before
// calling this — keeping the SQL function dumb means tests can
// assert on the guard logic in isolation.
func SetDisabled(ctx context.Context, d *sql.DB, uid uuid.UUID, disabled bool) error {
	if d == nil || uid == uuid.Nil {
		return fmt.Errorf("nil db or user id")
	}
	_, err := d.ExecContext(ctx,
		`UPDATE users SET disabled = $1 WHERE id = $2`, disabled, uid,
	)
	return err
}

// OnboardingCompleted reports whether the user has finished the
// first-run onboarding stepper. Returns true for legacy rows that
// predate the onboarding_completed column (migration 0026 back-fills
// them to TRUE). Returns true when d is nil so callers in no-DB mode
// never show the stepper.
func OnboardingCompleted(ctx context.Context, d *sql.DB, uid uuid.UUID) (bool, error) {
	if d == nil || uid == uuid.Nil {
		return true, nil
	}
	var done bool
	err := d.QueryRowContext(ctx,
		`SELECT onboarding_completed FROM users WHERE id = $1`, uid,
	).Scan(&done)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return done, nil
}

// SetOnboardingCompleted marks the user's onboarding stepper as
// finished. Idempotent — safe to call twice.
func SetOnboardingCompleted(ctx context.Context, d *sql.DB, uid uuid.UUID) error {
	if d == nil || uid == uuid.Nil {
		return fmt.Errorf("nil db or user id")
	}
	_, err := d.ExecContext(ctx,
		`UPDATE users SET onboarding_completed = TRUE WHERE id = $1`, uid,
	)
	return err
}

// CreateUser pre-provisions a user row from the admin endpoint.
// Auth is OIDC-only, so this does NOT issue a password — the row
// just reserves the deterministic UUIDv5 for the username and
// stamps role/email/display_name. When the user later signs in via
// OIDC with the same preferred_username, EnsureUserFull's upsert
// lands on this row and the pre-set role survives.
//
// Returns ErrUserExists if a row with the same id is already
// present; callers should NOT silently turn that into an upsert,
// because the admin's intent is "create new", not "edit existing".
func CreateUser(ctx context.Context, d *sql.DB, username, email, displayName, role string) (uuid.UUID, error) {
	u := strings.ToLower(strings.TrimSpace(username))
	if u == "" {
		return uuid.Nil, fmt.Errorf("username is required")
	}
	// Display name is required because the Kratos identity schema
	// rejects empty traits.display_name on create; catching it at
	// the rivolt boundary so a half-broken row never gets
	// pushed to Vault.
	dn := strings.TrimSpace(displayName)
	if dn == "" {
		return uuid.Nil, fmt.Errorf("display name is required")
	}
	r := strings.ToLower(strings.TrimSpace(role))
	if r == "" {
		r = "user"
	}
	switch r {
	case "user", "admin":
	default:
		return uuid.Nil, fmt.Errorf("invalid role %q", role)
	}
	id := UserIDFor(u)
	src, tagged := signupInfo(ctx)
	res, err := d.ExecContext(ctx, `
		INSERT INTO users (id, username, email, display_name, role, signup_client, signup_source)
		VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), $5, $6, $7)
		ON CONFLICT (id) DO NOTHING
	`, id, u, strings.TrimSpace(email), dn, r, src.Client, src.Source)
	if err != nil {
		return uuid.Nil, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return uuid.Nil, ErrUserExists
	}
	if tagged {
		observeSignup(ctx, id, src)
	}
	return id, nil
}

// LookupUsername returns the display-friendly name for a user UUID,
// preferring display_name (set by OIDC sign-in from the IdP's `name`
// claim) and falling back to the bare username column. Returns the
// empty string for an unknown UUID; callers treat that as "no
// username available" rather than as an error.
func LookupUsername(ctx context.Context, d *sql.DB, uid uuid.UUID) (string, error) {
	if uid == uuid.Nil {
		return "", nil
	}
	var displayName, username sql.NullString
	err := d.QueryRowContext(ctx,
		`SELECT display_name, username FROM users WHERE id = $1`, uid,
	).Scan(&displayName, &username)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if displayName.Valid && displayName.String != "" {
		return displayName.String, nil
	}
	return username.String, nil
}

// LookupUserEmail returns the user's email address, or "" when the row
// has no email (admin-created accounts may lack one) or the UUID is
// unknown. Used to address transactional mail (re-auth notice) to the
// account owner.
func LookupUserEmail(ctx context.Context, d *sql.DB, uid uuid.UUID) (string, error) {
	if uid == uuid.Nil {
		return "", nil
	}
	var email sql.NullString
	err := d.QueryRowContext(ctx,
		`SELECT email FROM users WHERE id = $1`, uid,
	).Scan(&email)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(email.String), nil
}

// RawUsernameByID returns the raw username column for a user by id,
// regardless of whether display_name is set. Used by the admin
// delete path to identify the row in the IdP backend (Kratos),
// which is keyed on the email/credential identifier. Returns the
// empty string for an unknown UUID.
func RawUsernameByID(ctx context.Context, d *sql.DB, uid uuid.UUID) (string, error) {
	if uid == uuid.Nil {
		return "", nil
	}
	var username sql.NullString
	err := d.QueryRowContext(ctx,
		`SELECT username FROM users WHERE id = $1`, uid,
	).Scan(&username)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return username.String, nil
}

// Rebind rewrites `?` placeholders into Postgres `$N` style. Safe to
// call on a query that has no placeholders. Ignores `?` inside
// single- or double-quoted string literals so we don't clobber data.
//
// Kept cheap and inline because it runs on every query — ~a dozen
// instructions per placeholder. A sync.Map cache would complicate
// call sites for effectively zero wall-clock benefit on Rivolt's
// query volume.
func Rebind(query string) string {
	if !strings.Contains(query, "?") {
		return query
	}
	var (
		out strings.Builder
		n   int
	)
	out.Grow(len(query) + 8)
	inSingle, inDouble := false, false
	for i := 0; i < len(query); i++ {
		c := query[i]
		switch {
		case c == '\'' && !inDouble:
			inSingle = !inSingle
			out.WriteByte(c)
		case c == '"' && !inSingle:
			inDouble = !inDouble
			out.WriteByte(c)
		case c == '?' && !inSingle && !inDouble:
			n++
			fmt.Fprintf(&out, "$%d", n)
		default:
			out.WriteByte(c)
		}
	}
	return out.String()
}

// OpenNoMigrateWith is OpenNoMigrate with session settings sent at connect time (pgx runtime parameters), for the repair CLIs' operator path:
// every connection of the pool starts with rivolt.operator_action set, whatever the transaction layout of the repair.
func OpenNoMigrateWith(ctx context.Context, dsn string, settings map[string]string) (*sql.DB, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, fmt.Errorf("DATABASE_URL is empty")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse dsn: %w", err)
	}
	for k, v := range settings {
		cfg.RuntimeParams[k] = v
	}
	d := stdlib.OpenDB(*cfg)
	n, _ := SystemPoolSize(os.Getenv)
	d.SetMaxOpenConns(n)
	d.SetMaxIdleConns(min(5, n))
	d.SetConnMaxIdleTime(PoolIdleTimeout)
	if err := d.PingContext(ctx); err != nil {
		_ = d.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return d, nil
}
