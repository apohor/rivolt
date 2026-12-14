// Package recordgate holds the one SQL condition that says whether an account may have its Rivian session used (the Pro-only model's pause,
// docs/PRO_ONLY_MODEL.md section 4). It is set once at boot from the entitlements policy (entitlements.RecordingAllowedSQL over the users
// alias "ru") and read by every query that picks sessions or vehicles to stream: the lease candidates, the subscribable vehicle sets, the list
// of users with a session and the stream owner choice. It lives in its own package so those packages do not import each other. Unset, or
// "TRUE", it means no gate, and every query is exactly what it was.
package recordgate

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// Alias is the name the condition gives the users row it reads; a query that includes the condition joins users under this alias.
const Alias = "ru"

var gate atomic.Value // string

// Set installs the condition; call it once at boot, before any query runs. "" and "TRUE" mean no gate.
func Set(expr string) {
	if expr == "TRUE" {
		expr = ""
	}
	gate.Store(expr)
}

// Expr is the condition ("" when there is none).
func Expr() string {
	s, _ := gate.Load().(string)
	return s
}

// And is " AND (<condition>)" for appending to a WHERE clause, or "" when there is no gate.
func And() string {
	if e := Expr(); e != "" {
		return " AND (" + e + ")"
	}
	return ""
}

// Join is " JOIN users ru ON ru.id = <col>" for a query that needs the users row, or "" when there is no gate.
func Join(col string) string {
	if Expr() == "" {
		return ""
	}
	return " JOIN users " + Alias + " ON " + Alias + ".id = " + col
}

// readTimeout bounds one read of the condition.
const readTimeout = 3 * time.Second

// Allowed asks whether one account may have its Rivian session used now. With no gate it is always true. A failed read is true too (a
// database error must not pause anyone), as is a missing user row (nothing to pause). db must be the system pool: the condition reads
// entitlements, which row-level security hides from a user's own connection.
func Allowed(ctx context.Context, db *sql.DB, user uuid.UUID) bool {
	ok, _ := allowed(ctx, db, user)
	return ok
}

// allowed is Allowed with the read error, so a caller can tell an answer from a fail-open default.
func allowed(ctx context.Context, db *sql.DB, user uuid.UUID) (bool, error) {
	e := Expr()
	if e == "" || db == nil {
		return true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	var ok bool
	err := db.QueryRowContext(ctx, `SELECT `+e+` FROM users `+Alias+` WHERE `+Alias+`.id = $1`, user).Scan(&ok)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return true, nil
	case err != nil:
		return true, err
	}
	return ok, nil
}

// Paused returns the accounts among users that the condition does not allow, in one read bounded by readTimeout. A failed read returns none
// (fail open) and the error.
func Paused(ctx context.Context, db *sql.DB, users []uuid.UUID) ([]uuid.UUID, error) {
	e := Expr()
	if e == "" || db == nil || len(users) == 0 {
		return nil, nil
	}
	ids := make([]string, len(users))
	for i, u := range users {
		ids[i] = u.String()
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	rows, err := db.QueryContext(ctx, `SELECT `+Alias+`.id FROM users `+Alias+` WHERE `+Alias+`.id = ANY($1::uuid[]) AND NOT (`+e+`)`, "{"+strings.Join(ids, ",")+"}")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var u uuid.UUID
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// Cached wraps Allowed with a short per-account memory so a burst of Rivian calls reads the database once. ttl <= 0 disables the memory. Only
// a real answer is remembered: a failed read (or a cancelled request) is allowed this once and asked again next time.
func Cached(db *sql.DB, user uuid.UUID, ttl time.Duration) func(context.Context) bool {
	var mu sync.Mutex
	var at time.Time
	var last bool
	return func(ctx context.Context) bool {
		if Expr() == "" {
			return true
		}
		mu.Lock()
		if ttl > 0 && !at.IsZero() && time.Since(at) < ttl {
			v := last
			mu.Unlock()
			return v
		}
		mu.Unlock()
		v, err := allowed(ctx, db, user)
		if err != nil {
			return true
		}
		mu.Lock()
		at, last = time.Now(), v
		mu.Unlock()
		return v
	}
}
