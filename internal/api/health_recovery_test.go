package api

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeRecovery is a one-query Postgres: select pg_is_in_recovery() answers val, or fails with err. calls counts the queries.
type fakeRecovery struct {
	val   bool
	err   error
	calls atomic.Int32
}

func (f *fakeRecovery) Connect(context.Context) (driver.Conn, error) { return &fakeConn{f}, nil }
func (f *fakeRecovery) Driver() driver.Driver                        { return nil }

type fakeConn struct{ f *fakeRecovery }

func (c *fakeConn) Prepare(string) (driver.Stmt, error) { return &fakeStmt{c.f}, nil }
func (c *fakeConn) Close() error                        { return nil }
func (c *fakeConn) Begin() (driver.Tx, error)           { return nil, errors.New("no tx") }

type fakeStmt struct{ f *fakeRecovery }

func (s *fakeStmt) Close() error  { return nil }
func (s *fakeStmt) NumInput() int { return 0 }
func (s *fakeStmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("no exec")
}
func (s *fakeStmt) Query([]driver.Value) (driver.Rows, error) {
	s.f.calls.Add(1)
	if s.f.err != nil {
		return nil, s.f.err
	}
	return &fakeRows{val: s.f.val}, nil
}

type fakeRows struct {
	val  bool
	done bool
}

func (r *fakeRows) Columns() []string { return []string{"pg_is_in_recovery"} }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.val
	return nil
}

func healthCode(h http.HandlerFunc) int {
	rr := httptest.NewRecorder()
	h(rr, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	return rr.Code
}

func TestHealthFailsOnlyWhenTheDatabaseIsInRecovery(t *testing.T) {
	for _, c := range []struct {
		name string
		f    *fakeRecovery
		want int
	}{
		{"primary", &fakeRecovery{val: false}, 200},
		{"replica in recovery", &fakeRecovery{val: true}, 503},
		{"query error keeps the old behaviour", &fakeRecovery{err: errors.New("connection refused")}, 200},
	} {
		db := sql.OpenDB(c.f)
		if got := healthCode(handleHealth("dev", db)); got != c.want {
			t.Errorf("%s: /api/health = %d, want %d", c.name, got, c.want)
		}
		db.Close()
	}
	if got := healthCode(handleHealth("dev", nil)); got != 200 {
		t.Errorf("no database wired: /api/health = %d, want 200", got)
	}
}

func TestHealthBodyNamesTheReason(t *testing.T) {
	db := sql.OpenDB(&fakeRecovery{val: true})
	defer db.Close()
	rr := httptest.NewRecorder()
	handleHealth("dev", db)(rr, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	body := rr.Body.String()
	if rr.Code != 503 || !strings.Contains(body, `"ok":false`) || !strings.Contains(body, "recovery") {
		t.Errorf("got %d %s", rr.Code, body)
	}
}

func TestRecoveryCheckIsCachedAndFollowsThePromotion(t *testing.T) {
	f := &fakeRecovery{val: true}
	db := sql.OpenDB(f)
	defer db.Close()
	c := newRecoveryCheck(db, 50*time.Millisecond)
	for i := 0; i < 20; i++ {
		if !c.inRecovery(context.Background()) {
			t.Fatal("want in recovery")
		}
	}
	if n := f.calls.Load(); n != 1 {
		t.Errorf("20 probes made %d queries, want 1", n)
	}
	f.val = false // promoted
	time.Sleep(80 * time.Millisecond)
	if c.inRecovery(context.Background()) {
		t.Error("still in recovery after the ttl and a promotion")
	}
}

func TestRecoveryCheckKeepsTheLastDefiniteAnswerThroughAnError(t *testing.T) {
	f := &fakeRecovery{val: true}
	db := sql.OpenDB(f)
	defer db.Close()
	c := newRecoveryCheck(db, 10*time.Millisecond)
	if !c.inRecovery(context.Background()) {
		t.Fatal("want in recovery")
	}
	f.err = errors.New("connection refused")
	time.Sleep(20 * time.Millisecond)
	if !c.inRecovery(context.Background()) {
		t.Error("a blip flipped a known replica to healthy")
	}
}

func TestRecoveryCheckCancelledRequestLeavesTheCacheAlone(t *testing.T) {
	f := &fakeRecovery{val: true}
	db := sql.OpenDB(f)
	defer db.Close()
	c := newRecoveryCheck(db, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the probe disconnected before the query ran
	if !c.inRecovery(ctx) {
		t.Error("cancelled request: want the real answer (in recovery)")
	}
	if !c.inRecovery(context.Background()) {
		t.Error("the cancelled request poisoned the cached answer")
	}
	if n := f.calls.Load(); n != 1 {
		t.Errorf("%d queries, want 1", n)
	}
}
