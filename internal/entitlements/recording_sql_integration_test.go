//go:build integration

package entitlements

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/testpg"
)

// RecordingAllowedSQL and Policy.AccessFor agree on every case, on one clock: the account is allowed to record exactly when its phase is not
// paused. The cases are the unit test's, inserted as real rows (the table's own constraints apply: a trial or founding row has an end, so a
// case with none gets one far away, which changes nothing for either side).
func TestRecordingAllowedSQLMatchesAccessFor(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	pool, err := db.Open(ctx, testpg.DSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	S := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	p := Policy{From: S, Trial: 30 * dayD, Grace: 7 * dayD}
	far := S.Add(3000 * dayD)
	for i, c := range accessCases(S) {
		if c.name == "model off is no phase" || c.created.IsZero() {
			continue // users.created_at is NOT NULL, so the unknown-age case cannot exist as a row (the SQL's IS NULL arm is a fail-open guard only)
		}
		uid, err := db.EnsureUser(ctx, pool, fmt.Sprintf("recsql-%d-%s", i, uuid.NewString()[:8]))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.ExecContext(ctx, `UPDATE users SET created_at = $2 WHERE id = $1`, uid, c.created); err != nil {
			t.Fatalf("%s: created_at: %v", c.name, err)
		}
		var rows []Row
		for _, r := range c.rows {
			if r.PeriodEnd == nil && (r.Source == SourceTrial || r.Source == SourceFounding) {
				e := far
				r.PeriodEnd = &e
			}
			if r.UpdatedAt.IsZero() {
				r.UpdatedAt = c.created
				if r.UpdatedAt.IsZero() {
					r.UpdatedAt = S
				}
			}
			if _, err := pool.ExecContext(ctx, `INSERT INTO entitlements (user_id, source, status, current_period_end, updated_at) VALUES ($1, $2, $3, $4, $5)`,
				uid, r.Source, r.Status, r.PeriodEnd, r.UpdatedAt); err != nil {
				t.Fatalf("%s: insert %s: %v", c.name, r.Source, err)
			}
			rows = append(rows, r)
		}
		if !c.truck.IsZero() {
			var vid uuid.UUID
			if err := pool.QueryRowContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model) VALUES ($1, $2, 'R1S') RETURNING id`, uid, "recsql-"+uuid.NewString()).Scan(&vid); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.ExecContext(ctx, `UPDATE vehicles SET created_at = $2 WHERE id = $1`, vid, c.truck); err != nil {
				t.Fatal(err)
			}
		}
		want := p.AccessFor(p.WithTrial(rows, c.created, c.truck), c.created, c.now).Phase != PhasePaused
		var got bool
		q := `SELECT ` + RecordingAllowedSQL(p, fmt.Sprintf("'%s'::timestamptz", c.now.UTC().Format(time.RFC3339Nano)), uuid.Nil, "u") + ` FROM users u WHERE u.id = $1`
		if err := pool.QueryRowContext(ctx, q, uid).Scan(&got); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != want {
			t.Errorf("%s: SQL allows recording = %v, AccessFor says %v (phase %s)", c.name, got, want, c.phase)
		}
	}
	if got := RecordingAllowedSQL(Policy{}, "now()", uuid.Nil, "u"); got != "TRUE" {
		t.Errorf("model off: %q, want TRUE", got)
	}
}
