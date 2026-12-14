package entitlements

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// fakeDB answers the entitlements read with no rows and fails the creation-time read: the case where a failed lookup must not read as an old
// free account.
type fakeDB struct{}

func (fakeDB) Open(string) (driver.Conn, error) { return fakeConn{}, nil }

type fakeConn struct{}

func (fakeConn) Prepare(q string) (driver.Stmt, error) { return fakeStmt{q}, nil }
func (fakeConn) Close() error                          { return nil }
func (fakeConn) Begin() (driver.Tx, error)             { return nil, errors.New("no tx") }

type fakeStmt struct{ q string }

func (fakeStmt) Close() error  { return nil }
func (fakeStmt) NumInput() int { return -1 }
func (fakeStmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("no exec")
}
func (s fakeStmt) Query([]driver.Value) (driver.Rows, error) {
	if strings.Contains(s.q, "FROM users") {
		return nil, errors.New("users read failed")
	}
	return fakeRows{}, nil
}

type fakeRows struct{}

func (fakeRows) Columns() []string {
	return []string{"source", "status", "current_period_end", "updated_at", "cancel_at_period_end"}
}
func (fakeRows) Close() error              { return nil }
func (fakeRows) Next([]driver.Value) error { return io.EOF }

func init() { sql.Register("entitlements-failopen", fakeDB{}) }

// With the model on, a failed read of the account's creation time is an error, so Pro (which fails open) says Pro: a new account in its trial
// is never shown as an old free one. With the model off the read stays as it was (a zero time, no error).
func TestFailedCreationReadFailsOpenWithTheModelOn(t *testing.T) {
	d, err := sql.Open("entitlements-failopen", "")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	uid := uuid.New()
	on := New(d, Config{Billing: true, Policy: Policy{From: t0, Trial: 30 * dayD, Grace: 7 * dayD}})
	if _, err := on.State(context.Background(), uid); err == nil {
		t.Error("model on: State returned no error for a failed creation read")
	}
	if !on.Pro(context.Background(), uid) {
		t.Error("model on: a failed lookup did not fail open")
	}
	off := New(d, Config{Billing: true})
	off.now = func() time.Time { return t0 }
	if st, err := off.State(context.Background(), uid); err != nil || st.Pro {
		t.Errorf("model off: %+v %v, want today's answer (free, no error)", st, err)
	}
}
