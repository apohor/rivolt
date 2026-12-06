package flags

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Row is one flags row as stored. A flag with no row reads as Missing, with
// an empty value and a zero UpdatedAt.
type Row struct {
	Name      string          `json:"name"`
	Value     json.RawMessage `json:"value"`
	UpdatedAt time.Time       `json:"updated_at"`
	UpdatedBy string          `json:"updated_by,omitempty"`
	Missing   bool            `json:"missing,omitempty"`
}

// Rows reads the named flags straight from Postgres (not the cached
// snapshot), so an admin sees what is stored and its version.
func (s *Store) Rows(ctx context.Context, names []string) (map[string]Row, error) {
	out := make(map[string]Row, len(names))
	for _, n := range names {
		out[n] = Row{Name: n, Value: json.RawMessage("{}"), Missing: true}
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT name, value, updated_at, COALESCE(updated_by, '') FROM flags WHERE name = ANY($1)`, names)
	if err != nil {
		return nil, fmt.Errorf("select flags: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r Row
		var raw []byte
		if err := rows.Scan(&r.Name, &raw, &r.UpdatedAt, &r.UpdatedBy); err != nil {
			return nil, fmt.Errorf("scan flag row: %w", err)
		}
		r.Value = json.RawMessage(raw)
		out[r.Name] = r
	}
	return out, rows.Err()
}

// ErrStale is returned by SetIfUnchanged when the row changed (or appeared)
// since the version the caller read.
var ErrStale = errors.New("flag changed since it was read")

// SetIfUnchanged stores value for name only if the row is still at the
// version the caller read: ifUpdatedAt is that row's updated_at, or the zero
// time when the caller saw no row. With auditID (the admin_audit row of the
// request, 0 for none) it also records the full value before and after in
// flag_history, in the same transaction, so the change can be reverted. It
// then refreshes the local snapshot; other pods pick the change up within
// DefaultPollInterval. The caller validates value (internal/adminconfig).
func (s *Store) SetIfUnchanged(ctx context.Context, name string, value json.RawMessage, actor string, ifUpdatedAt time.Time, auditID int64) (time.Time, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return time.Time{}, fmt.Errorf("write flag %q: %w", name, err)
	}
	defer func() { _ = tx.Rollback() }()
	// The row as it stands, locked: the version check and the before value are the same read.
	var before []byte
	var cur time.Time
	err = tx.QueryRowContext(ctx, `SELECT value, updated_at FROM flags WHERE name = $1 FOR UPDATE`, name).Scan(&before, &cur)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		before = nil
	case err != nil:
		return time.Time{}, fmt.Errorf("write flag %q: %w", name, err)
	}
	var at time.Time
	if ifUpdatedAt.IsZero() {
		err = tx.QueryRowContext(ctx, `
			INSERT INTO flags (name, value, updated_at, updated_by)
			VALUES ($1, $2, now(), $3)
			ON CONFLICT (name) DO NOTHING
			RETURNING updated_at`, name, []byte(value), actor).Scan(&at)
	} else {
		// Compared at microsecond precision, Postgres's own.
		err = tx.QueryRowContext(ctx, `
			UPDATE flags SET value = $2, updated_at = now(), updated_by = $3
			WHERE name = $1 AND date_trunc('microseconds', updated_at) = date_trunc('microseconds', $4::timestamptz)
			RETURNING updated_at`, name, []byte(value), actor, ifUpdatedAt).Scan(&at)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, ErrStale
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("write flag %q: %w", name, err)
	}
	if auditID > 0 {
		var b any
		if before != nil {
			b = before
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO flag_history (audit_id, name, before, after, actor) VALUES ($1, $2, $3, $4, $5)`,
			auditID, name, b, []byte(value), actor); err != nil {
			return time.Time{}, fmt.Errorf("write flag %q history: %w", name, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return time.Time{}, fmt.Errorf("write flag %q: %w", name, err)
	}
	if rerr := s.refresh(ctx); rerr != nil {
		s.logger.Warn("flags: refresh after write failed; peers and this pod catch up on the next poll", "flag", name, "err", rerr.Error())
	}
	return at, nil
}

// HistoryRow is one change recorded by SetIfUnchanged.
type HistoryRow struct {
	AuditID int64           `json:"audit_id"`
	Name    string          `json:"name"`
	Before  json.RawMessage `json:"before"` // nil: no row was stored
	After   json.RawMessage `json:"after"`
	Actor   string          `json:"actor,omitempty"`
	At      time.Time       `json:"at"`
}

// ErrNoHistory: no change is recorded for that audit row.
var ErrNoHistory = errors.New("no flag history for that audit row")

// History returns the change recorded for an admin_audit row that still
// exists (a purged audit row's history is never served).
func (s *Store) History(ctx context.Context, auditID int64) (HistoryRow, error) {
	h := HistoryRow{AuditID: auditID}
	var before, after []byte
	err := s.db.QueryRowContext(ctx,
		`SELECT h.name, h.before, h.after, h.actor, h.at FROM flag_history h
		 JOIN admin_audit a ON a.id = h.audit_id WHERE h.audit_id = $1`, auditID).Scan(&h.Name, &before, &after, &h.Actor, &h.At)
	if errors.Is(err, sql.ErrNoRows) {
		return h, ErrNoHistory
	}
	if err != nil {
		return h, fmt.Errorf("read flag history: %w", err)
	}
	if before != nil {
		h.Before = json.RawMessage(before)
	}
	h.After = json.RawMessage(after)
	return h, nil
}
