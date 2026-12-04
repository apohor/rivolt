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
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// readyDB is a fake Postgres for R1: it answers the readiness query with val (or err, or after delay), records every statement, and
// counts the connections it opens.
type readyDB struct {
	mu       sync.Mutex
	val      bool
	err      error
	delay    time.Duration
	block    chan struct{} // when set, a query waits for it to close (or its context)
	queries  []string
	execs    atomic.Int32
	connects atomic.Int32
}

func (f *readyDB) set(val bool, err error) {
	f.mu.Lock()
	f.val, f.err = val, err
	f.mu.Unlock()
}

func (f *readyDB) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.queries...)
}

func (f *readyDB) Connect(context.Context) (driver.Conn, error) {
	f.connects.Add(1)
	return &readyConn{f}, nil
}
func (f *readyDB) Driver() driver.Driver { return nil }

type readyConn struct{ f *readyDB }

func (c *readyConn) Prepare(q string) (driver.Stmt, error) {
	return nil, errors.New("prepare not expected: " + q)
}
func (c *readyConn) Close() error              { return nil }
func (c *readyConn) Begin() (driver.Tx, error) { return nil, errors.New("no tx") }
func (c *readyConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	c.f.execs.Add(1)
	return nil, errors.New("no exec")
}
func (c *readyConn) QueryContext(ctx context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	f := c.f
	f.mu.Lock()
	f.queries = append(f.queries, q)
	val, err, delay, block := f.val, f.err, f.delay, f.block
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err != nil {
		return nil, err
	}
	return &readyRows{val: val}, nil
}

type readyRows struct {
	val  bool
	done bool
}

func (r *readyRows) Columns() []string { return []string{"ready"} }
func (r *readyRows) Close() error      { return nil }
func (r *readyRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.val
	return nil
}

// readyPool opens the fake as the readiness pool, sized like db.OpenReadinessPool.
func readyPool(t *testing.T, f *readyDB) *sql.DB {
	t.Helper()
	d := sql.OpenDB(f)
	d.SetMaxOpenConns(1)
	d.SetMaxIdleConns(1)
	t.Cleanup(func() { d.Close() })
	return d
}

// oryStub is a Kratos or Hydra health endpoint answering code.
func oryStub(t *testing.T, code *atomic.Int32) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health/ready" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(int(code.Load()))
	}))
	t.Cleanup(s.Close)
	return s
}

func okCode() *atomic.Int32 {
	c := &atomic.Int32{}
	c.Store(http.StatusOK)
	return c
}

// rig is a primary database with Kratos and Hydra up: ready.
type rig struct {
	db            *readyDB
	kratos, hydra *atomic.Int32
	check         *ReadyCheck
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{db: &readyDB{val: true}, kratos: okCode(), hydra: okCode()}
	r.check = NewReadyCheck(ReadyConfig{
		DB:        readyPool(t, r.db),
		KratosURL: oryStub(t, r.kratos).URL + "/health/ready",
		HydraURL:  oryStub(t, r.hydra).URL + "/health/ready",
	})
	r.check.memo = 0 // every request checks, unless a test is about the memo
	return r
}

func serveReady(c *ReadyCheck, site string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	handleReady(c, site)(rr, httptest.NewRequest(http.MethodGet, "/api/ready", nil))
	return rr
}

func getReady(h http.Handler, path string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "http://rivolt.test"+path, nil))
	return rr
}

// R1, R2, R3: 200 only when all three hold; anything false, failing or slow is 503.
func TestReadyRule(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(*rig)
		want int
		why  string
	}{
		{"writable primary, sign-in up", func(*rig) {}, 200, ""},
		{"replica or read-only", func(r *rig) { r.db.set(false, nil) }, 503, "database: not the writable primary"},
		{"database error", func(r *rig) { r.db.set(true, errors.New("connection refused")) }, 503, "database: connection refused"},
		{"database slow", func(r *rig) { r.db.delay = 2 * time.Second }, 503, "database: context deadline exceeded"},
		{"kratos down", func(r *rig) { r.kratos.Store(503) }, 503, "kratos: health answered 503"},
		{"hydra down", func(r *rig) { r.hydra.Store(500) }, 503, "hydra: health answered 500"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			c.set(r)
			rr := serveReady(r.check, "lab")
			if rr.Code != c.want {
				t.Fatalf("code %d, want %d (body %q)", rr.Code, c.want, rr.Body.String())
			}
			if c.want == 200 && rr.Body.String() != "ok\n" {
				t.Errorf("200 body %q, want the fixed ok", rr.Body.String())
			}
			if c.why != "" && !strings.Contains(rr.Body.String(), c.why) {
				t.Errorf("body %q does not name %q", rr.Body.String(), c.why)
			}
		})
	}
}

// A slow Ory endpoint fails its check at the 1 s timeout, not at the client's leisure.
func TestReadyOryTimeout(t *testing.T) {
	r := newRig(t)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		select {
		case <-time.After(5 * time.Second):
		case <-req.Context().Done():
		}
	}))
	defer slow.Close()
	r.check.cfg.HydraURL = slow.URL + "/health/ready"
	start := time.Now()
	rr := serveReady(r.check, "")
	if rr.Code != 503 || !strings.Contains(rr.Body.String(), "hydra") {
		t.Fatalf("code %d body %q, want 503 naming hydra", rr.Code, rr.Body.String())
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("answered after %s, want about the 1 s check timeout", d)
	}
}

// The answer never takes longer than the budget (under the load balancer monitor's 5 s timeout), whatever the checks do.
func TestReadyBudget(t *testing.T) {
	r := newRig(t)
	r.check.checkTimeout = time.Minute // a check that would run past the budget
	r.check.budget = 200 * time.Millisecond
	r.db.block = make(chan struct{})
	defer close(r.db.block)
	start := time.Now()
	rr := serveReady(r.check, "")
	// The wait and the check share the budget, so either may end first: the answer is 503 at the budget both ways.
	if body := rr.Body.String(); rr.Code != 503 || !(strings.Contains(body, "budget") || strings.Contains(body, "deadline exceeded")) {
		t.Fatalf("code %d body %q, want 503 over budget", rr.Code, body)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("answered after %s, want the 200 ms budget", d)
	}
	if readyBudget > 3*time.Second || readyCheckTimeout > time.Second || readyMemo > time.Second {
		t.Errorf("budget %s, check timeout %s, memo %s: the design fixes 3 s, 1 s, 1 s", readyBudget, readyCheckTimeout, readyMemo)
	}
}

// The Dec 2 rule "no database call" is replaced by: exactly the R1 query, no write, no other statement.
func TestReadySendsOnlyTheR1Query(t *testing.T) {
	r := newRig(t)
	for range 3 {
		serveReady(r.check, "")
	}
	r.db.set(false, nil)
	serveReady(r.check, "")
	got := r.db.seen()
	if len(got) != 4 {
		t.Fatalf("%d statements, want 4 (one per check): %q", len(got), got)
	}
	for _, q := range got {
		if q != R1Query {
			t.Errorf("statement %q, want only %q", q, R1Query)
		}
	}
	if n := r.db.execs.Load(); n != 0 {
		t.Errorf("%d execs, want none", n)
	}
	if !strings.Contains(R1Query, "pg_is_in_recovery()") || !strings.Contains(R1Query, "transaction_read_only") {
		t.Errorf("R1 query %q does not check both recovery and read-only", R1Query)
	}
}

// One result per pod is reused for 1 s; after that the next probe checks again.
func TestReadyMemo(t *testing.T) {
	r := newRig(t)
	now := time.Unix(1_700_000_000, 0)
	r.check.now = func() time.Time { return now }
	r.check.memo = time.Second
	for range 5 {
		if rr := serveReady(r.check, ""); rr.Code != 200 {
			t.Fatalf("code %d", rr.Code)
		}
	}
	if n := len(r.db.seen()); n != 1 {
		t.Fatalf("%d queries within the memo, want 1", n)
	}
	r.db.set(false, nil)
	now = now.Add(999 * time.Millisecond)
	if rr := serveReady(r.check, ""); rr.Code != 200 {
		t.Errorf("within 1 s: code %d, want the memoized 200", rr.Code)
	}
	now = now.Add(2 * time.Millisecond)
	if rr := serveReady(r.check, ""); rr.Code != 503 {
		t.Errorf("after 1 s: code %d, want a fresh 503", rr.Code)
	}
	if n := len(r.db.seen()); n != 2 {
		t.Errorf("%d queries, want 2", n)
	}
}

// Concurrent probes share the one check in flight.
func TestReadySingleflight(t *testing.T) {
	r := newRig(t)
	r.db.block = make(chan struct{})
	var wg sync.WaitGroup
	codes := make([]int, 20)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = serveReady(r.check, "").Code
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(r.db.block)
	wg.Wait()
	for i, c := range codes {
		if c != 200 {
			t.Errorf("probe %d: %d", i, c)
		}
	}
	if n := len(r.db.seen()); n != 1 {
		t.Errorf("%d queries for 20 concurrent probes, want 1", n)
	}
}

// A connection that did not answer "writable primary" is discarded, so after a switchover the next check reaches the new primary
// through the -rw Service instead of asking the demoted instance forever. A good connection is kept.
func TestReadyDropsTheConnectionUnlessPrimary(t *testing.T) {
	r := newRig(t)
	for range 3 {
		serveReady(r.check, "")
	}
	if n := r.db.connects.Load(); n != 1 {
		t.Fatalf("%d connects for 3 good checks, want 1 (the connection is reused)", n)
	}
	r.db.set(false, nil)
	serveReady(r.check, "")
	serveReady(r.check, "")
	if n := r.db.connects.Load(); n != 2 {
		t.Errorf("%d connects, want 2 (the first not-primary answer dropped the kept connection, so the second dialled again)", n)
	}
	r.db.set(true, nil)
	if rr := serveReady(r.check, ""); rr.Code != 200 {
		t.Errorf("after the database is primary again: %d, want 200", rr.Code)
	}
	if n := r.db.connects.Load(); n != 3 {
		t.Errorf("%d connects, want 3 (the second not-primary answer dropped its connection too)", n)
	}
}

// DA MUST 2: a saturated request pool and system pool do not fail readiness, because R1 has its own connection.
func TestReadyAnswersWithTheRequestPoolsSaturated(t *testing.T) {
	r := newRig(t)
	busy := func() (*sql.DB, *readyDB) {
		f := &readyDB{val: true}
		d := sql.OpenDB(f)
		d.SetMaxOpenConns(1)
		t.Cleanup(func() { d.Close() })
		return d, f
	}
	reqDB, reqFake := busy()
	sysDB, sysFake := busy()
	for _, d := range []*sql.DB{reqDB, sysDB} {
		c, err := d.Conn(context.Background()) // the pool's only connection, held
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
	}
	h := New(Deps{Version: "test", DB: reqDB, SystemDB: sysDB, Ready: r.check, Site: "lab"})
	rr := getReady(h, "/api/ready")
	if rr.Code != 200 {
		t.Fatalf("/api/ready = %d (%q), want 200 on its own connection", rr.Code, rr.Body.String())
	}
	if len(reqFake.seen())+len(sysFake.seen()) != 0 {
		t.Error("/api/ready used the request or system pool")
	}
	if len(r.db.seen()) != 1 {
		t.Error("/api/ready did not use the readiness pool")
	}
}

func TestReadyIsNeverCached(t *testing.T) {
	r := newRig(t)
	for _, set := range []func(){func() {}, func() { r.db.set(false, nil) }} {
		set()
		if got := serveReady(r.check, "").Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
	}
}

// Router tests: the path is mounted where the tunnel and ingress reach it, with no session, not behind auth and not caught by the web
// bundle's fallback; it follows the strict check (not /api/health); and every answer, 200 or 503, names the site. No other path does.
func TestReadyThroughTheRealRouters(t *testing.T) {
	for _, shape := range []struct {
		name       string
		probesOnly bool
	}{{"full router", false}, {"probes-only role (ingest, jobs)", true}} {
		for _, primary := range []bool{true, false} {
			r := newRig(t)
			r.db.set(primary, nil)
			h := New(Deps{Version: "test", Ready: r.check, Site: "cloud", ProbesOnly: shape.probesOnly})
			rr := getReady(h, "/api/ready")
			want := map[bool]int{true: 200, false: 503}[primary]
			if rr.Code != want {
				t.Errorf("%s, primary=%v: GET /api/ready = %d, want %d", shape.name, primary, rr.Code, want)
			}
			if got := rr.Header().Get("x-rivolt-site"); got != "cloud" {
				t.Errorf("%s, primary=%v: x-rivolt-site = %q, want cloud", shape.name, primary, got)
			}
			if got := rr.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("%s: Cache-Control = %q, want no-store", shape.name, got)
			}
			if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
				t.Errorf("%s: Content-Type = %q (the SPA fallback would answer text/html)", shape.name, ct)
			}
			for _, other := range []string{"/api/health", "/healthz"} {
				if got := getReady(h, other).Header().Get("x-rivolt-site"); got != "" {
					t.Errorf("%s: %s carries x-rivolt-site %q; only /api/ready does", shape.name, other, got)
				}
			}
		}
	}
}

// With nothing wired (no database, no Ory: a bare install or an old test) the answer is 200 while the process answers, and no site
// header is sent without a site.
func TestReadyWithNothingWired(t *testing.T) {
	rr := serveReady(nil, "")
	if rr.Code != 200 || rr.Body.String() != "ok\n" {
		t.Errorf("code %d body %q, want 200 ok", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("x-rivolt-site"); got != "" {
		t.Errorf("x-rivolt-site = %q with no site", got)
	}
	c := NewReadyCheck(ReadyConfig{})
	if rr := serveReady(c, "lab"); rr.Code != 200 || rr.Header().Get("x-rivolt-site") != "lab" {
		t.Errorf("an empty config: code %d site %q, want 200 lab", rr.Code, rr.Header().Get("x-rivolt-site"))
	}
}

// The kubelet probes stay lenient: a replica site's pods must still turn Ready, or Argo health and Rollouts stall.
func TestKubeletProbesIgnoreStrictReadiness(t *testing.T) {
	r := newRig(t)
	r.db.set(false, nil)
	r.kratos.Store(503)
	h := New(Deps{Version: "test", Ready: r.check, Site: "cloud", ProbesOnly: true})
	if got := getReady(h, "/api/ready").Code; got != 503 {
		t.Fatalf("setup: /api/ready = %d, want 503", got)
	}
	for _, p := range []string{"/healthz", "/readyz"} {
		if got := getReady(h, p).Code; got != 200 {
			t.Errorf("%s = %d, want 200 while /api/ready is 503", p, got)
		}
	}
	if n := len(r.db.seen()); n != 1 {
		t.Errorf("%d readiness queries, want 1: the kubelet probes must not use the readiness pool", n)
	}
}

func TestReadyIsInTheGateAllowLists(t *testing.T) {
	if !adminOnlyPublic("/api/ready") {
		t.Error("the admin deployment gate refuses /api/ready")
	}
	if !demoOnlyPublic(http.MethodGet, "/api/ready", "") {
		t.Error("the standalone demo gate refuses /api/ready")
	}
}
