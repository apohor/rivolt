//go:build integration

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/deployconfig"
)

// The route serves what pods reported, no-store, with hidden settings named
// and never valued.
func TestAdminDeployConfigRoute(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	rep := deployconfig.Report{Pod: "rivolt-api-1", Site: "lab", Role: "api", Version: "v9",
		Vars: deployconfig.Collect([]string{"RIVOLT_SITE=lab", "RIVOLT_STRIPE_SECRET_KEY=sk_live_zzz"})}
	if err := deployconfig.Write(ctx, pool, rep); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	handleAdminDeployConfig(pool)(w, httptest.NewRequest(http.MethodGet, "/config/deploy", nil))
	body := w.Body.String()
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %q %s", w.Code, w.Header().Get("Cache-Control"), body)
	}
	if strings.Contains(body, "sk_live") || !strings.Contains(body, `{"name":"RIVOLT_STRIPE_SECRET_KEY"}`) || !strings.Contains(body, `{"name":"RIVOLT_SITE","value":"lab"}`) || !strings.Contains(body, `"keep_days":7`) {
		t.Fatalf("body %s", body)
	}
	w = httptest.NewRecorder()
	handleAdminDeployConfig(nil)(w, httptest.NewRequest(http.MethodGet, "/config/deploy", nil))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("no db: %d", w.Code)
	}
}
