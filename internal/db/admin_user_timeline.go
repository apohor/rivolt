package db

import (
	"context"
	"database/sql"
	"encoding/json"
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
