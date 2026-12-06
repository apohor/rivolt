package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// The admin user page's Timeline: one newest-first feed of what happened to
// an account, read from the tables that already record it. Each source is
// read newest first on its own (user_id, time) index with the page's limit,
// then the sources are merged, so a page costs a few short index scans
// however long the account's history. Product analytics (events) are left
// out on purpose: they follow the browser's Do Not Track promise, not the
// admin's needs. Nothing here holds a location, a VIN or an amount of money.

// TimelineItem is one entry. Detail holds only counts, states and short
// enum-like strings for its kind.
type TimelineItem struct {
	At     time.Time      `json:"at"`
	Kind   string         `json:"kind"` // signup, sign_in, vehicle_added, drive, charge, import, reauth_needed, admin
	Detail map[string]any `json:"detail,omitempty"`
}

// TimelineMax is the largest page.
const TimelineMax = 100

// AdminUserTimeline returns up to limit entries older than before (the zero
// time: from now), newest first.
func AdminUserTimeline(ctx context.Context, d *sql.DB, user uuid.UUID, before time.Time, limit int) ([]TimelineItem, error) {
	if limit <= 0 || limit > TimelineMax {
		limit = 50
	}
	if before.IsZero() {
		before = time.Now().Add(time.Minute)
	}
	const q = `
SELECT at, kind, detail FROM (
  (SELECT created_at AS at, 'signup' AS kind, '{}'::jsonb AS detail FROM users WHERE id = $1 AND created_at < $2)
  UNION ALL
  (SELECT needs_reauth_at, 'reauth_needed', '{}'::jsonb FROM users WHERE id = $1 AND needs_reauth AND needs_reauth_at < $2)
  UNION ALL
  (SELECT created_at, 'sign_in', jsonb_build_object('client', kind, 'revoked', revoked_at IS NOT NULL)
     FROM sessions WHERE user_id = $1 AND created_at < $2 ORDER BY created_at DESC LIMIT $3)
  UNION ALL
  (SELECT created_at, 'vehicle_added', jsonb_build_object('model', COALESCE(model, ''))
     FROM vehicles WHERE user_id = $1 AND created_at < $2 ORDER BY created_at DESC LIMIT $3)
  UNION ALL
  (SELECT started_at, 'drive', jsonb_build_object('minutes', round(extract(epoch FROM ended_at - started_at) / 60))
     FROM drives WHERE user_id = $1 AND started_at < $2 ORDER BY started_at DESC LIMIT $3)
  UNION ALL
  (SELECT started_at, 'charge', jsonb_build_object('minutes', round(extract(epoch FROM ended_at - started_at) / 60),
          'kwh', round(COALESCE(energy_added_kwh, 0)::numeric, 1), 'state', COALESCE(final_state, ''))
     FROM charges WHERE user_id = $1 AND started_at < $2 ORDER BY started_at DESC LIMIT $3)
  UNION ALL
  (SELECT started_at, 'import', jsonb_build_object('source', source, 'failed', error IS NOT NULL, 'undone', undone_at IS NOT NULL,
          'finished', finished_at IS NOT NULL, 'drives', drives, 'charges', charges)
     FROM imports WHERE user_id = $1 AND started_at < $2 ORDER BY started_at DESC LIMIT $3)
  UNION ALL
  (SELECT at, 'admin', jsonb_build_object('action', action, 'outcome', COALESCE(outcome, ''))
     FROM admin_audit WHERE target_user_id = $1 AND at < $2 ORDER BY id DESC LIMIT $3)
) t
ORDER BY at DESC
LIMIT $3`
	rows, err := d.QueryContext(ctx, q, user, before, limit)
	if err != nil {
		return nil, fmt.Errorf("admin user timeline: %w", err)
	}
	defer rows.Close()
	out := []TimelineItem{}
	for rows.Next() {
		var it TimelineItem
		var raw []byte
		if err := rows.Scan(&it.At, &it.Kind, &raw); err != nil {
			return nil, fmt.Errorf("admin user timeline: %w", err)
		}
		_ = json.Unmarshal(raw, &it.Detail)
		if len(it.Detail) == 0 {
			it.Detail = nil
		}
		out = append(out, it)
	}
	return out, rows.Err()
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
