package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// The admin site's fleet-wide Activity pages: a Live feed of the last day
// across every account, and an Errors summary of what is failing now. Both
// read the tables that already record the facts, never the product analytics
// events (they follow the browser's Do Not Track promise). Nothing here holds
// a location, a VIN or an amount of money; charges carry no energy figure.

// ActivityWindow is how far back the Live feed reaches.
const ActivityWindow = 24 * time.Hour

// ActivityItem is one Live feed entry: a timeline entry plus the account.
type ActivityItem struct {
	TimelineItem
	UserID uuid.UUID `json:"user_id"`
}

// activityKinds are the Live feed's kinds, a subset of the user timeline's.
var activityKinds = map[string]bool{"signup": true, "drive": true, "charge": true, "import": true}

// AdminActivity returns up to limit Live feed entries after cur (the zero
// cursor starts at the newest), newest first, from the last ActivityWindow,
// and the cursor of the last one. A cursor of a kind the feed doesn't carry,
// or whose key is not a uuid, is ErrBadCursor.
func AdminActivity(ctx context.Context, d *sql.DB, cur TimelineCursor, limit int) ([]ActivityItem, TimelineCursor, error) {
	if limit <= 0 || limit > TimelineMax {
		limit = 50
	}
	if cur.At.IsZero() {
		cur = TimelineCursor{At: time.Now().Add(time.Minute), Key: uuid.Nil.String()} // ties at a future time: none
	} else if _, err := uuid.Parse(cur.Key); err != nil || !activityKinds[cur.Kind] {
		return nil, cur, ErrBadCursor
	}
	q := activityQuery()
	since := time.Now().Add(-ActivityWindow)
	rows, err := d.QueryContext(ctx, q, cur.At, limit, cur.Kind, cur.Key, since)
	if err != nil {
		return nil, cur, fmt.Errorf("admin activity: %w", err)
	}
	defer rows.Close()
	out := []ActivityItem{}
	last := cur
	for rows.Next() {
		var it ActivityItem
		var raw []byte
		if err := rows.Scan(&it.At, &it.Kind, &it.Key, &it.UserID, &raw); err != nil {
			return nil, cur, fmt.Errorf("admin activity: %w", err)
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

// activityQuery is the Live feed query. Parameters: $1 the cursor time
// (upper bound), $2 the limit, $3 and $4 the cursor's kind and key, $5 the
// window's start (lower bound). Each source walks its (time, id) index
// between the bounds and stops after $2 rows.
func activityQuery() string {
	// Same tie rule as AdminUserTimeline: (time, kind, key) descending; $1 is
	// the upper range bound on each source's (time, id) index, $5 the lower.
	after := func(t, kind string) string {
		// Inside a source the kind is fixed, so a tie at $1 is settled by the kind, then by the id as a
		// uuid: the source's ORDER BY (time, id) is then its index order and needs no sort. A uuid's
		// order is its text order, so this matches the outer ORDER BY on the key text.
		return fmt.Sprintf("(%s <= $1 AND %s >= $5 AND (%s < $1 OR '%s' < $3::text OR ('%s' = $3::text AND id < $4::uuid)))", t, t, t, kind, kind)
	}
	// The inner ORDER BYs name the table's columns: a bare "id" there would be the output column
	// id::text (which Postgres also names "id") and need a sort instead of the index order.
	q := `
SELECT at, kind, key, user_id, detail FROM (
  (SELECT created_at AS at, 'signup' AS kind, id::text AS key, id AS user_id, '{}'::jsonb AS detail
     FROM users WHERE ` + after("created_at", "signup") + `
    ORDER BY users.created_at DESC, users.id DESC LIMIT $2)
  UNION ALL
  (SELECT started_at, 'drive', id::text, user_id,
          jsonb_build_object('minutes', round(extract(epoch FROM ended_at - started_at) / 60))
     FROM drives WHERE ` + after("started_at", "drive") + `
    ORDER BY drives.started_at DESC, drives.id DESC LIMIT $2)
  UNION ALL
  (SELECT started_at, 'charge', id::text, user_id,
          jsonb_build_object('minutes', round(extract(epoch FROM ended_at - started_at) / 60), 'state', COALESCE(final_state, ''))
     FROM charges WHERE ` + after("started_at", "charge") + `
    ORDER BY charges.started_at DESC, charges.id DESC LIMIT $2)
  UNION ALL
  (SELECT started_at, 'import', id::text, user_id,
          jsonb_build_object('source', source, 'failed', error IS NOT NULL, 'undone', undone_at IS NOT NULL,
                             'finished', finished_at IS NOT NULL, 'drives', drives, 'charges', charges)
     FROM imports WHERE ` + after("started_at", "import") + `
    ORDER BY imports.started_at DESC, imports.id DESC LIMIT $2)
) t
ORDER BY at DESC, kind DESC, key DESC
LIMIT $2`
	return q
}

// FleetErrorSample is how many affected accounts each kind lists.
const FleetErrorSample = 20

// FailedImportsWindow is how far back the Errors page counts failed imports.
const FailedImportsWindow = 7 * 24 * time.Hour

// FleetErrorKind is one kind of failure: how many accounts have it, and the
// most recent ones (at most FleetErrorSample). The UI looks them up with the
// users list's ?ids form.
type FleetErrorKind struct {
	Kind    string      `json:"kind"`
	Count   int         `json:"count"`
	UserIDs []uuid.UUID `json:"user_ids"`
	// Reasons counts the reauth kind by its classified reason (the gate's
	// enum-like reason text, cut to errTextMax); other kinds leave it out.
	Reasons []FleetErrorReason `json:"reasons,omitempty"`
}

// FleetErrorReason is a count for one reauth reason.
type FleetErrorReason struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// The stuck-session queries, as AdminFleetErrors runs them ($1 the age in the count; $1 the limit and $2 the age in
// the list). The EXPLAIN check reads these same strings.
var (
	stuckCountQuery = `SELECT count(DISTINCT user_id) FROM (` + stuckSessionUsers("$1") + `) s`
	stuckUsersQuery = `SELECT user_id FROM (` + stuckSessionUsers("$2") + `) s GROUP BY user_id ORDER BY max(at) DESC, user_id LIMIT $1`
)

// AdminFleetErrors reads what is failing now across the fleet: reauth needed
// (users_needs_reauth_idx, partial; newest first), streaming but quiet for
// NoDataAfter (the users list's quiet set; by id), failed imports in
// FailedImportsWindow (imports_started_at_id_idx; accounts, newest failure
// first), a failing Rivian receipts sync (newest attempt first; one narrow
// row per account, read whole: a partial index measured little gain and would
// cost the sync's HOT updates) and stuck sessions: an open live drive or charge
// not written for StuckSessionAfter (admin_live.go; most recent first). Error texts other than the reauth reason are
// not returned: the user page shows them.
func AdminFleetErrors(ctx context.Context, d *sql.DB) ([]FleetErrorKind, error) {
	out := make([]FleetErrorKind, 0, 5)
	type src struct {
		kind  string
		count string
		users string
		args  []any
	}
	srcs := []src{
		{"reauth_needed",
			`SELECT count(*) FROM users WHERE needs_reauth`,
			`SELECT id FROM users WHERE needs_reauth ORDER BY needs_reauth_at DESC NULLS LAST, id LIMIT $1`, nil},
		{"no_data",
			`WITH ` + quietCTE("$1") + ` SELECT count(*) FROM quiet`,
			`WITH ` + quietCTE("$2") + ` SELECT id FROM quiet ORDER BY id LIMIT $1`, []any{pgInterval(NoDataAfter)}},
		{"import_failed",
			`SELECT count(DISTINCT user_id) FROM imports WHERE started_at >= $1 AND error IS NOT NULL`,
			`SELECT user_id FROM imports WHERE started_at >= $2 AND error IS NOT NULL
			  GROUP BY user_id ORDER BY max(started_at) DESC, user_id LIMIT $1`, []any{time.Now().Add(-FailedImportsWindow)}},
		{"receipts_failed",
			`SELECT count(*) FROM rivian_receipt_sync WHERE last_error IS NOT NULL`,
			`SELECT user_id FROM rivian_receipt_sync WHERE last_error IS NOT NULL ORDER BY last_attempt_at DESC, user_id LIMIT $1`, nil},
		{"stuck_session", stuckCountQuery, stuckUsersQuery, []any{pgInterval(StuckSessionAfter)}},
	}
	for _, s := range srcs {
		k := FleetErrorKind{Kind: s.kind, UserIDs: []uuid.UUID{}}
		if err := d.QueryRowContext(ctx, s.count, s.args...).Scan(&k.Count); err != nil {
			return nil, fmt.Errorf("admin fleet errors: %s count: %w", s.kind, err)
		}
		if k.Count > 0 {
			rows, err := d.QueryContext(ctx, s.users, append([]any{FleetErrorSample}, s.args...)...)
			if err != nil {
				return nil, fmt.Errorf("admin fleet errors: %s users: %w", s.kind, err)
			}
			for rows.Next() {
				var id uuid.UUID
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return nil, fmt.Errorf("admin fleet errors: %s users: %w", s.kind, err)
				}
				k.UserIDs = append(k.UserIDs, id)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return nil, fmt.Errorf("admin fleet errors: %s users: %w", s.kind, err)
			}
		}
		if s.kind == "reauth_needed" && k.Count > 0 {
			r, err := reauthReasons(ctx, d)
			if err != nil {
				return nil, err
			}
			k.Reasons = r
		}
		out = append(out, k)
	}
	return out, nil
}

// reauthReasons groups the accounts needing reauth by reason, top 10.
func reauthReasons(ctx context.Context, d *sql.DB) ([]FleetErrorReason, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT COALESCE(needs_reauth_reason, ''), count(*) FROM users WHERE needs_reauth
		 GROUP BY 1 ORDER BY 2 DESC, 1 LIMIT 10`)
	if err != nil {
		return nil, fmt.Errorf("admin fleet errors: reauth reasons: %w", err)
	}
	defer rows.Close()
	out := []FleetErrorReason{}
	for rows.Next() {
		var r FleetErrorReason
		if err := rows.Scan(&r.Reason, &r.Count); err != nil {
			return nil, fmt.Errorf("admin fleet errors: reauth reasons: %w", err)
		}
		r.Reason = cut(r.Reason)
		out = append(out, r)
	}
	return out, rows.Err()
}
