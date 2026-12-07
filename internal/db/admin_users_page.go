package db

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// The admin Users list, paged in the database so it holds up with many
// users: search and filters are SQL, the page is a keyset (newest first, by
// created_at then id, on users_created_at_id_idx from migration 0132), and the per-row
// columns (adminUserCols) are computed for that page only.

// AdminUserFilter is one of the list's filter chips.
type AdminUserFilter string

const (
	AdminUsersAll       AdminUserFilter = "all"
	AdminUsersAttention AdminUserFilter = "attention" // reauth, no data, or purge pending
	AdminUsersReauth    AdminUserFilter = "reauth"
	AdminUsersNoData    AdminUserFilter = "nodata" // leased and connected, but nothing for NoDataAfter
	AdminUsersAdmins    AdminUserFilter = "admins"
	AdminUsersDisabled  AdminUserFilter = "disabled"
	AdminUsersLive      AdminUserFilter = "live" // a vehicle driving or charging now (admin_live.go)
)

// ParseAdminUserFilter maps "" and unknown values to all.
func ParseAdminUserFilter(s string) AdminUserFilter {
	switch f := AdminUserFilter(s); f {
	case AdminUsersAttention, AdminUsersReauth, AdminUsersNoData, AdminUsersAdmins, AdminUsersDisabled, AdminUsersLive:
		return f
	}
	return AdminUsersAll
}

// NoDataAfter is how long a leased, connected vehicle may go without data
// before the list flags its owner (web/src/lib/adminUsers.ts NO_DATA_AFTER_MS).
const NoDataAfter = 2 * time.Hour

// PurgeListedAfter is when the list shows the purge countdown on an account
// that was never warned (web/src/lib/adminUsers.ts PURGE_WARN_DAYS).
const PurgeListedAfter = 90 * 24 * time.Hour

// MaxAdminUsersPage bounds one page.
const MaxAdminUsersPage = 200

// AdminUsersQuery selects a page.
type AdminUsersQuery struct {
	Q      string // case-insensitive substring of username, email or display name
	Filter AdminUserFilter
	Limit  int    // 1..MaxAdminUsersPage
	Cursor string // NextCursor of the previous page; "" for the first
}

// AdminUsersPage is one page, newest account first.
type AdminUsersPage struct {
	Users      []AdminUserRow `json:"users"`
	NextCursor string         `json:"next_cursor,omitempty"` // "" on the last page
}

// AdminUserCounts are the chip counts over every user (the search does not
// narrow them).
type AdminUserCounts struct {
	All          int `json:"all"`
	Attention    int `json:"attention"`
	Reauth       int `json:"reauth"`
	NoData       int `json:"nodata"`
	Admins       int `json:"admins"`
	Disabled     int `json:"disabled"`
	Live         int `json:"live"`          // a vehicle driving or charging now
	ActiveAdmins int `json:"active_admins"` // admins not disabled: the last one cannot be demoted, disabled or deleted
}

// ErrBadCursor is a cursor this package did not make.
var ErrBadCursor = errors.New("bad cursor")

func encodeCursor(at time.Time, id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString([]byte(at.UTC().Format(time.RFC3339Nano) + "|" + id.String()))
}

func decodeCursor(c string) (time.Time, uuid.UUID, error) {
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, uuid.Nil, ErrBadCursor
	}
	at, id, ok := strings.Cut(string(raw), "|")
	if !ok {
		return time.Time{}, uuid.Nil, ErrBadCursor
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return time.Time{}, uuid.Nil, ErrBadCursor
	}
	u, err := uuid.Parse(id)
	if err != nil {
		return time.Time{}, uuid.Nil, ErrBadCursor
	}
	return t, u, nil
}

// quietCTE is the users whose Rivian is connected (and not asking for a
// re-sign-in, and not disabled), with a vehicle leased to a pod, and no
// vehicle data for NoDataAfter. It starts from the unexpired leases, so it
// costs one probe per streaming vehicle, however many users there are.
// Parameter: the NoDataAfter interval.
func quietCTE(p string) string {
	return `quiet AS (
		SELECT qu.id FROM users qu
		 WHERE qu.id IN (SELECT v.user_id FROM subscription_leases l
		                   JOIN vehicles v ON v.rivian_vehicle_id = l.vehicle_id
		                  WHERE l.expires_at > now())
		   AND NOT qu.needs_reauth AND NOT qu.disabled
		   AND EXISTS (SELECT 1 FROM user_secrets s WHERE s.user_id = qu.id AND s.name = 'rivian.session')
		   AND COALESCE((SELECT MAX(vs.at) FROM vehicles v
		                  CROSS JOIN LATERAL (SELECT at FROM vehicle_state
		                                       WHERE vehicle_id = v.id ORDER BY at DESC LIMIT 1) vs
		                 WHERE v.user_id = qu.id), '-infinity'::timestamptz) < now() - ` + p + `::interval
	)`
}

// purgePending mirrors web/src/lib/adminUsers.ts purge(): never connected,
// no vehicle, not an admin or disabled, and warned or past the warning day.
// Parameter: the PurgeListedAfter interval.
func purgePending(p string) string {
	// The column tests come first: Postgres keeps this order inside an OR, so
	// the two index probes run only for accounts old enough or warned.
	return `((u.inactive_warned_at IS NOT NULL OR u.created_at <= now() - ` + p + `::interval)
		AND u.role <> 'admin' AND NOT u.disabled
		AND NOT EXISTS (SELECT 1 FROM vehicles v WHERE v.user_id = u.id)
		AND NOT EXISTS (SELECT 1 FROM user_secrets s WHERE s.user_id = u.id AND s.name = 'rivian.session'))`
}

// filterSQL is the filter's predicate; arg adds a parameter only when the
// predicate uses one (an unused parameter has no type and fails the query).
func filterSQL(f AdminUserFilter, arg func(any) string) string {
	switch f {
	case AdminUsersReauth:
		return `u.needs_reauth`
	case AdminUsersNoData:
		return `u.id IN (SELECT id FROM quiet)`
	case AdminUsersAdmins:
		return `u.role = 'admin'`
	case AdminUsersDisabled:
		return `u.disabled`
	case AdminUsersLive:
		// From the open rows (partial indexes): a few rows, however many users there are.
		return `u.id IN (` + liveUsers(liveAgeSQL) + `)`
	case AdminUsersAttention:
		// A union of three narrow sets, not one OR over every row: each part
		// can use its own index (the lease-driven quiet set above all).
		return `u.id IN (SELECT id FROM users WHERE needs_reauth
		                 UNION SELECT id FROM quiet
		                 UNION SELECT u.id FROM users u WHERE ` + purgePending(arg(pgInterval(PurgeListedAfter))) + `)`
	}
	return `TRUE`
}

// likePattern escapes LIKE's wildcards in a search.
func likePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(strings.TrimSpace(q)) + "%"
}

// ListUsersPageForAdmin returns one page of the admin list.
func ListUsersPageForAdmin(ctx context.Context, d *sql.DB, q AdminUsersQuery) (AdminUsersPage, error) {
	if d == nil {
		return AdminUsersPage{Users: []AdminUserRow{}}, nil
	}
	if q.Limit <= 0 || q.Limit > MaxAdminUsersPage {
		q.Limit = MaxAdminUsersPage
	}
	args := adminUserArgs() // $1..$4
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	where := []string{filterSQL(q.Filter, arg)}
	if s := strings.TrimSpace(q.Q); s != "" {
		p := arg(likePattern(s))
		where = append(where, `(u.username ILIKE `+p+` OR u.email ILIKE `+p+` OR u.display_name ILIKE `+p+`)`)
	}
	if q.Cursor != "" {
		at, id, err := decodeCursor(q.Cursor)
		if err != nil {
			return AdminUsersPage{}, err
		}
		where = append(where, `(u.created_at, u.id) < (`+arg(at)+`::timestamptz, `+arg(id)+`::uuid)`)
	}
	with := ""
	if q.Filter == AdminUsersNoData || q.Filter == AdminUsersAttention {
		with = `WITH ` + quietCTE(arg(pgInterval(NoDataAfter))) + ` `
	}
	limit := arg(q.Limit + 1) // one more says whether there is a next page
	// The page is chosen first (filters only), then the per-row columns are
	// computed for it alone.
	query := with + `SELECT ` + adminUserCols + `
		FROM (SELECT u.id FROM users u
		       WHERE ` + strings.Join(where, " AND ") + `
		       ORDER BY u.created_at DESC, u.id DESC
		       LIMIT ` + limit + `) page
		JOIN users u ON u.id = page.id
		ORDER BY u.created_at DESC, u.id DESC`
	rows, err := d.QueryContext(ctx, query, args...)
	if err != nil {
		return AdminUsersPage{}, fmt.Errorf("list users page for admin: %w", err)
	}
	users, err := scanAdminUsers(rows)
	if err != nil {
		return AdminUsersPage{}, err
	}
	out := AdminUsersPage{Users: users}
	if out.Users == nil {
		out.Users = []AdminUserRow{}
	}
	if len(out.Users) > q.Limit {
		out.Users = out.Users[:q.Limit]
		last := out.Users[len(out.Users)-1]
		out.NextCursor = encodeCursor(last.CreatedAt, last.ID)
	}
	return out, nil
}

// AdminUsersByID returns the list rows of the given users (at most
// MaxAdminUsersPage), in no particular order; unknown ids are left out.
func AdminUsersByID(ctx context.Context, d *sql.DB, ids []uuid.UUID) ([]AdminUserRow, error) {
	if d == nil || len(ids) == 0 {
		return []AdminUserRow{}, nil
	}
	if len(ids) > MaxAdminUsersPage {
		ids = ids[:MaxAdminUsersPage]
	}
	strs := make([]string, len(ids))
	for i, id := range ids {
		strs[i] = id.String()
	}
	args := append(adminUserArgs(), strs)
	rows, err := d.QueryContext(ctx, `SELECT `+adminUserCols+` FROM users u WHERE u.id = ANY($5::uuid[])`, args...)
	if err != nil {
		return nil, fmt.Errorf("admin users by id: %w", err)
	}
	users, err := scanAdminUsers(rows)
	if users == nil && err == nil {
		users = []AdminUserRow{}
	}
	return users, err
}

// CountUsersForAdmin returns the chip counts in one pass over users.
func CountUsersForAdmin(ctx context.Context, d *sql.DB) (AdminUserCounts, error) {
	var c AdminUserCounts
	if d == nil {
		return c, nil
	}
	// Plain columns in one pass; the two computed sets (quiet, attention)
	// counted from their narrow parts, as the filters select them.
	err := d.QueryRowContext(ctx, `WITH `+quietCTE("$1")+`
		SELECT (SELECT count(*) FROM quiet),
		       (SELECT count(*) FROM (SELECT id FROM users WHERE needs_reauth
		                              UNION SELECT id FROM quiet
		                              UNION SELECT u.id FROM users u WHERE `+purgePending("$2")+`) a),
		       count(*),
		       count(*) FILTER (WHERE u.needs_reauth),
		       count(*) FILTER (WHERE u.role = 'admin'),
		       count(*) FILTER (WHERE u.disabled),
		       count(*) FILTER (WHERE u.role = 'admin' AND NOT u.disabled),
		       (SELECT count(*) FROM (`+liveUsers(liveAgeSQL)+`) lu)
		  FROM users u`,
		pgInterval(NoDataAfter), pgInterval(PurgeListedAfter)).
		Scan(&c.NoData, &c.Attention, &c.All, &c.Reauth, &c.Admins, &c.Disabled, &c.ActiveAdmins, &c.Live)
	if err != nil {
		return c, fmt.Errorf("count users for admin: %w", err)
	}
	return c, nil
}
