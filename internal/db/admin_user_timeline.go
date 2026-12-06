package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

// The admin user page's Timeline: one newest-first feed of what happened to
// an account, read from the tables that already record it. Each source is
// read newest first on its own (user_id, time) index, with the cursor's time
// as the range bound and the page's limit, then the sources are merged; a
// page reads about limit rows per source, plus any that tie the cursor's
// time. Product analytics (events) are left
// out on purpose: they follow the browser's Do Not Track promise, not the
// admin's needs. Nothing here holds a location, a VIN or an amount of money.

// TimelineItem is one entry. Detail holds only counts, states and short
// enum-like strings for its kind.
type TimelineItem struct {
	At     time.Time      `json:"at"`
	Key    string         `json:"key"`  // the row's id (a uuid, or an admin_audit id as 20 digits)
	Kind   string         `json:"kind"` // signup, sign_in, vehicle_added, drive, charge, import, reauth_needed, admin
	Detail map[string]any `json:"detail,omitempty"`
}

// TimelineMax is the largest page.
const TimelineMax = 100

// TimelineCursor is where a page starts: entries strictly after it in the
// feed's order (time, then kind, then the row's key, all descending), so
// entries with equal times are never skipped or repeated across pages.
// The zero cursor starts at the newest.
type TimelineCursor struct {
	At   time.Time
	Kind string
	Key  string
}

// String is the cursor as the API passes it: the time in UTC, the kind and
// the key, separated by "~".
func (c TimelineCursor) String() string {
	return c.At.UTC().Format(time.RFC3339Nano) + "~" + c.Kind + "~" + c.Key
}

// ParseTimelineCursor reads String's form.
func ParseTimelineCursor(s string) (TimelineCursor, error) {
	parts := strings.SplitN(s, "~", 3)
	if len(parts) != 3 {
		return TimelineCursor{}, fmt.Errorf("timeline cursor: want time~kind~key")
	}
	t, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return TimelineCursor{}, fmt.Errorf("timeline cursor: %w", err)
	}
	if !timelineKinds[parts[1]] {
		return TimelineCursor{}, fmt.Errorf("timeline cursor: unknown kind")
	}
	if !cursorKey.MatchString(parts[2]) {
		return TimelineCursor{}, fmt.Errorf("timeline cursor: key must be a uuid or 20 digits")
	}
	return TimelineCursor{At: t, Kind: parts[1], Key: parts[2]}, nil
}

// timelineKinds are the feed's kinds; a cursor names one of them.
var timelineKinds = map[string]bool{
	"signup": true, "reauth_needed": true, "sign_in": true, "vehicle_added": true,
	"drive": true, "charge": true, "import": true, "admin": true,
}

// cursorKey is a row key as the feed writes it: a uuid's text, or an
// admin_audit id padded to 20 digits.
var cursorKey = regexp.MustCompile(`^(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9]{20})$`)

// AdminUserTimeline returns up to limit entries after cur, newest first, and
// the cursor of the last one.
func AdminUserTimeline(ctx context.Context, d *sql.DB, user uuid.UUID, cur TimelineCursor, limit int) ([]TimelineItem, TimelineCursor, error) {
	if limit <= 0 || limit > TimelineMax {
		limit = 50
	}
	if cur.At.IsZero() {
		cur = TimelineCursor{At: time.Now().Add(time.Minute)}
	}
	// after(t, kind, key): the row comes after the cursor in (time, kind, key) descending order. Each
	// source has one kind, so inside a source the order is (time, key), which its ORDER BY follows.
	after := func(t, kind, key string) string {
		// The leading t <= $2 is the index range condition; the OR only settles ties at $2.
		return fmt.Sprintf("(%s <= $2 AND (%s < $2 OR ('%s', %s) < ($4::text, $5::text)))", t, t, kind, key)
	}
	q := `
SELECT at, kind, key, detail FROM (
  (SELECT created_at AS at, 'signup' AS kind, id::text AS key, '{}'::jsonb AS detail FROM users
    WHERE id = $1 AND ` + after("created_at", "signup", "id::text") + `)
  UNION ALL
  (SELECT needs_reauth_at, 'reauth_needed', id::text, '{}'::jsonb FROM users
    WHERE id = $1 AND needs_reauth AND ` + after("needs_reauth_at", "reauth_needed", "id::text") + `)
  UNION ALL
  (SELECT created_at, 'sign_in', id::text, jsonb_build_object('client', kind, 'revoked', revoked_at IS NOT NULL)
     FROM sessions WHERE user_id = $1 AND ` + after("created_at", "sign_in", "id::text") + `
    ORDER BY created_at DESC, id::text DESC LIMIT $3)
  UNION ALL
  (SELECT created_at, 'vehicle_added', id::text, jsonb_build_object('model', COALESCE(model, ''))
     FROM vehicles WHERE user_id = $1 AND ` + after("created_at", "vehicle_added", "id::text") + `
    ORDER BY created_at DESC, id::text DESC LIMIT $3)
  UNION ALL
  (SELECT started_at, 'drive', id::text, jsonb_build_object('minutes', round(extract(epoch FROM ended_at - started_at) / 60))
     FROM drives WHERE user_id = $1 AND ` + after("started_at", "drive", "id::text") + `
    ORDER BY started_at DESC, id::text DESC LIMIT $3)
  UNION ALL
  (SELECT started_at, 'charge', id::text, jsonb_build_object('minutes', round(extract(epoch FROM ended_at - started_at) / 60),
          'kwh', round(COALESCE(energy_added_kwh, 0)::numeric, 1), 'state', COALESCE(final_state, ''))
     FROM charges WHERE user_id = $1 AND ` + after("started_at", "charge", "id::text") + `
    ORDER BY started_at DESC, id::text DESC LIMIT $3)
  UNION ALL
  (SELECT started_at, 'import', id::text, jsonb_build_object('source', source, 'failed', error IS NOT NULL, 'undone', undone_at IS NOT NULL,
          'finished', finished_at IS NOT NULL, 'drives', drives, 'charges', charges)
     FROM imports WHERE user_id = $1 AND ` + after("started_at", "import", "id::text") + `
    ORDER BY started_at DESC, id::text DESC LIMIT $3)
  UNION ALL
  (SELECT at, 'admin', lpad(id::text, 20, '0'), jsonb_build_object('action', action, 'outcome', COALESCE(outcome, ''))
     FROM admin_audit WHERE target_user_id = $1 AND ` + after("at", "admin", "lpad(id::text, 20, '0')") + `
    ORDER BY at DESC, id DESC LIMIT $3)
) t
ORDER BY at DESC, kind DESC, key DESC
LIMIT $3`
	rows, err := d.QueryContext(ctx, q, user, cur.At, limit, cur.Kind, cur.Key)
	if err != nil {
		return nil, cur, fmt.Errorf("admin user timeline: %w", err)
	}
	defer rows.Close()
	out := []TimelineItem{}
	last := cur
	for rows.Next() {
		var it TimelineItem
		var raw []byte
		if err := rows.Scan(&it.At, &it.Kind, &it.Key, &raw); err != nil {
			return nil, cur, fmt.Errorf("admin user timeline: %w", err)
		}
		_ = json.Unmarshal(raw, &it.Detail)
		if len(it.Detail) == 0 {
			it.Detail = nil
		}
		out = append(out, it)
		last = TimelineCursor{At: it.At, Kind: it.Kind, Key: it.Key}
	}
	return out, last, rows.Err()
}

// AdminSession is a live app session as the admin user page lists it: no
// token, no IP address.
type AdminSession struct {
	ID         uuid.UUID `json:"id"`
	Client     string    `json:"client"` // web or app
	Device     string    `json:"device,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// AdminUserSessions lists a user's live sessions, most recently used first
// (sessions_user_id_idx; a user has a handful).
func AdminUserSessions(ctx context.Context, d *sql.DB, user uuid.UUID) ([]AdminSession, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT id, kind, COALESCE(NULLIF(device_label, ''), ''), created_at, last_seen_at, expires_at
		  FROM sessions
		 WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > now()
		 ORDER BY last_seen_at DESC
		 LIMIT 200`, user)
	if err != nil {
		return nil, fmt.Errorf("admin user sessions: %w", err)
	}
	defer rows.Close()
	out := []AdminSession{}
	for rows.Next() {
		var s AdminSession
		if err := rows.Scan(&s.ID, &s.Client, &s.Device, &s.CreatedAt, &s.LastSeenAt, &s.ExpiresAt); err != nil {
			return nil, fmt.Errorf("admin user sessions: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// AdminUserErrors is what is failing for one account right now, for the
// admin user page's Errors section. Error texts are cut to errTextMax.
type AdminUserErrors struct {
	Reauth struct {
		Needed bool       `json:"needed"`
		Reason string     `json:"reason,omitempty"`
		At     *time.Time `json:"at,omitempty"`
	} `json:"reauth"`
	FailedImports []AdminFailedImport `json:"failed_imports"`
	Receipts      *AdminReceiptSync   `json:"receipts,omitempty"` // nil: never synced
}

// AdminFailedImport is one import that ended in an error (no file name).
type AdminFailedImport struct {
	ID     uuid.UUID `json:"id"`
	At     time.Time `json:"at"`
	Source string    `json:"source"`
	Error  string    `json:"error"`
	Undone bool      `json:"undone"`
}

// AdminReceiptSync is the Rivian receipts sync state for the account.
type AdminReceiptSync struct {
	LastAttemptAt time.Time  `json:"last_attempt_at"`
	LastSuccessAt *time.Time `json:"last_success_at,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
}

const errTextMax = 300

func cut(s string) string {
	r := []rune(s)
	if len(r) <= errTextMax {
		return s
	}
	return string(r[:errTextMax-1]) + "…"
}

// AdminUserErrorsFor reads the account's current failures: the Rivian reauth
// gate, the last 20 failed imports (imports_user_started) and the receipts
// sync. nil, nil when the user doesn't exist.
func AdminUserErrorsFor(ctx context.Context, d *sql.DB, user uuid.UUID) (*AdminUserErrors, error) {
	out := &AdminUserErrors{FailedImports: []AdminFailedImport{}}
	var reason sql.NullString
	var at sql.NullTime
	err := d.QueryRowContext(ctx, `SELECT needs_reauth, needs_reauth_reason, needs_reauth_at FROM users WHERE id = $1`, user).
		Scan(&out.Reauth.Needed, &reason, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("admin user errors: %w", err)
	}
	if out.Reauth.Needed {
		out.Reauth.Reason = cut(reason.String)
		if at.Valid {
			t := at.Time
			out.Reauth.At = &t
		}
	}
	rows, err := d.QueryContext(ctx, `
		SELECT id, started_at, source, error, undone_at IS NOT NULL FROM imports
		 WHERE user_id = $1 AND error IS NOT NULL
		 ORDER BY started_at DESC LIMIT 20`, user)
	if err != nil {
		return nil, fmt.Errorf("admin user errors: imports: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var f AdminFailedImport
		if err := rows.Scan(&f.ID, &f.At, &f.Source, &f.Error, &f.Undone); err != nil {
			return nil, fmt.Errorf("admin user errors: imports: %w", err)
		}
		f.Error = cut(f.Error)
		out.FailedImports = append(out.FailedImports, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var rs AdminReceiptSync
	var ok sql.NullTime
	var lastErr sql.NullString
	err = d.QueryRowContext(ctx, `SELECT last_attempt_at, last_success_at, last_error FROM rivian_receipt_sync WHERE user_id = $1`, user).
		Scan(&rs.LastAttemptAt, &ok, &lastErr)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, fmt.Errorf("admin user errors: receipts: %w", err)
	default:
		if ok.Valid {
			t := ok.Time
			rs.LastSuccessAt = &t
		}
		rs.LastError = cut(lastErr.String)
		out.Receipts = &rs
	}
	return out, nil
}
