package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/apohor/rivolt/internal/rivian"
)

// With no state monitor, the live-session endpoint used to read the session over REST (getLiveSessionHistory). It now
// answers from what it has, the zeroed payload, and sends nothing to Rivian, even with a signed-in client.
func TestLiveSessionWithoutMonitorSendsNoRequest(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	lc := rivian.NewLive().WithEndpoint(srv.URL + "/gateway").WithChargingEndpoint(srv.URL + "/charging")
	lc.Restore(rivian.Session{UserSessionToken: "u", AppSessionToken: "a", CSRFToken: "c", AuthenticatedAt: time.Now()})

	rec := stateGet(handleLiveSessionForwarded(lc, nil, nil, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("%d requests sent to Rivian, want 0", n)
	}
	var got struct {
		VehicleID string  `json:"vehicle_id"`
		Active    bool    `json:"active"`
		PowerKW   float64 `json:"power_kw"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.VehicleID != fwdVehicle || got.Active || got.PowerKW != 0 {
		t.Fatalf("want the zeroed session for %s, got %+v", fwdVehicle, got)
	}
}
