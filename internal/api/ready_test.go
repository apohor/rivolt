package api

import (
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func getReady(h http.Handler, path string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "http://rivolt.test"+path, nil))
	return rr
}

// /api/ready is the load balancer's steering check: 200 whenever the process answers, whatever the dependencies do.
func TestReadyAnswers200WithEveryDependencyFailing(t *testing.T) {
	// The handler takes no dependency at all, so there is nothing to hand it. The proof is behavioural: a replica
	// database, a failing database and a lease that is not held all make /api/health 503 or fail, and /api/ready is still 200.
	replica := &fakeRecovery{val: true}
	db := sql.OpenDB(replica)
	if got := healthCode(handleHealth("dev", db, func() bool { return false })); got != http.StatusServiceUnavailable {
		t.Fatalf("setup: /api/health = %d, want 503", got)
	}
	before := replica.calls.Load()
	closed := sql.OpenDB(&fakeRecovery{err: errors.New("connection refused")})
	closed.Close()
	rr := httptest.NewRecorder()
	handleReady()(rr, httptest.NewRequest(http.MethodGet, "/api/ready", nil))
	if rr.Code != http.StatusOK {
		t.Errorf("/api/ready = %d, want 200", rr.Code)
	}
	if replica.calls.Load() != before {
		t.Error("/api/ready queried the database")
	}
	db.Close()
}

func TestReadyIsNeverCached(t *testing.T) {
	rr := httptest.NewRecorder()
	handleReady()(rr, httptest.NewRequest(http.MethodGet, "/api/ready", nil))
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

// Router tests: the path is mounted where the tunnel and ingress reach it, with no session, not behind auth and not caught by the
// web bundle's fallback; and it stays 200 while /api/health is 503, on every router shape that serves /api/health.
func TestReadyThroughTheRealRouters(t *testing.T) {
	replica := &fakeRecovery{val: true}
	db := sql.OpenDB(replica)
	defer db.Close()
	notHeld := func() bool { return false }
	for _, c := range []struct {
		name string
		d    Deps
	}{
		{"full router", Deps{Version: "test", SystemDB: db, LeaseHeld: notHeld}},
		{"probes-only role (ingest, jobs)", Deps{Version: "test", SystemDB: db, LeaseHeld: notHeld, ProbesOnly: true}},
	} {
		h := New(c.d)
		if got := getReady(h, "/api/health").Code; got != http.StatusServiceUnavailable {
			t.Fatalf("%s: setup: /api/health = %d, want 503", c.name, got)
		}
		before := replica.calls.Load()
		rr := getReady(h, "/api/ready")
		if rr.Code != http.StatusOK {
			t.Errorf("%s: GET /api/ready = %d, want 200", c.name, rr.Code)
		}
		if got := rr.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", c.name, got)
		}
		if ct := rr.Header().Get("Content-Type"); ct == "" || ct[:4] != "text" {
			t.Errorf("%s: Content-Type = %q (the SPA fallback would answer text/html)", c.name, ct)
		}
		if body := rr.Body.String(); body != "ok\n" {
			t.Errorf("%s: body %q, want ok", c.name, body)
		}
		if replica.calls.Load() != before {
			t.Errorf("%s: /api/ready queried the database", c.name)
		}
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
