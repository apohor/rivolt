//go:build integration

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/apohor/rivolt/internal/db"
)

// A truck with no lease answers 404 to GET /lease (the iOS app reads that), and 200 with a JSON null when the caller asks with
// ?missing=null (the web: a browser logs every 404 in the console, even one the page expects).
func TestLeaseGetMissingNull(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	uid, err := db.EnsureUser(ctx, pool, "lease-none")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model) VALUES ($1, 'lease-none-veh', 'R1S')`, uid); err != nil {
		t.Fatal(err)
	}
	get := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		rc := chi.NewRouteContext()
		rc.URLParams.Add("vehicleID", "lease-none-veh")
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rc))
		rec := httptest.NewRecorder()
		handleLeaseGet(pool)(uid, rec, req)
		return rec
	}
	if rec := get("/api/vehicles/lease-none-veh/lease"); rec.Code != http.StatusNotFound {
		t.Fatalf("plain GET with no lease: %d, want 404", rec.Code)
	}
	if rec := get("/api/vehicles/lease-none-veh/lease?missing=null"); rec.Code != http.StatusOK || rec.Body.String() != "null\n" {
		t.Fatalf("GET ?missing=null with no lease: %d %q, want 200 null", rec.Code, rec.Body.String())
	}
}
