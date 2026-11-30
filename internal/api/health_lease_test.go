package api

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealthLeaseGuard(t *testing.T) {
	held := func(v bool) func() bool { return func() bool { return v } }
	for _, c := range []struct {
		name     string
		recovery bool
		lease    func() bool
		want     int
		reason   string
	}{
		{"guard off (nil)", false, nil, 200, ""},
		{"lease held", false, held(true), 200, ""},
		{"lease not held", false, held(false), 503, "lease not held"},
		{"recovery only", true, held(true), 503, "recovery"},
		{"both: recovery is reported first", true, held(false), 503, "recovery"},
	} {
		db := sql.OpenDB(&fakeRecovery{val: c.recovery})
		rr := httptest.NewRecorder()
		handleHealth("dev", db, c.lease)(rr, httptest.NewRequest(http.MethodGet, "/api/health", nil))
		if rr.Code != c.want || (c.reason != "" && !strings.Contains(rr.Body.String(), c.reason)) {
			t.Errorf("%s: %d %s", c.name, rr.Code, rr.Body.String())
		}
		db.Close()
	}
}

// The kubelet probes ignore the lease: a fenced pod stays alive and ready, so nothing restart-loops.
func TestProbesIgnoreTheLease(t *testing.T) {
	rr := httptest.NewRecorder()
	handleHealthz()(rr, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rr.Code != 200 {
		t.Fatal(rr.Code)
	}
	rr = httptest.NewRecorder()
	handleReadyz(nil)(rr, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rr.Code != 200 {
		t.Fatal(rr.Code)
	}
}
