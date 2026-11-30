package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/applebill"
	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/entitlements"
	"github.com/apohor/rivolt/internal/logging"
)

// With RIVOLT_BILLING_IOS on and RIVOLT_APPLE_IAP_MIN_BUILD set, builds before it (1.4.3 to 1.5.0 have a purchase sheet but no Stripe-billed
// guard) and requests without the build header are told billing_enabled false; the web is untouched.
func TestAuthMeBillingIOSHoldsOnlyFromTheMinBuild(t *testing.T) {
	db := sql.OpenDB(meNoDB{})
	defer db.Close()
	demo := uuid.New()
	ent := entitlements.New(db, entitlements.Config{Billing: true, Demo: demo})
	for _, c := range []struct {
		name   string
		bearer bool
		build  string
		min    int
		want   bool
	}{
		{"build 110", true, "110", 111, false},
		{"build 111", true, "111", 111, true},
		{"build 112", true, "112", 111, true},
		{"no header", true, "", 111, false},
		{"malformed header", true, "abc", 111, false},
		{"no gate configured", true, "", 0, true},
		{"web, no header", false, "", 111, true},
	} {
		ctx := auth.WithUser(context.Background(), demo)
		if c.bearer {
			ctx = logging.WithAuthMethod(ctx, logging.AuthBearer)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil).WithContext(ctx)
		if c.build != "" {
			req.Header.Set("X-Rivolt-App-Build", c.build)
		}
		rec := httptest.NewRecorder()
		handleMeEnrichedPlan(newMeAuth(t), nil, false, nil, false, ent, true, c.min, nil)(rec, req)
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: %v: %s", c.name, err, rec.Body.String())
		}
		if body["billing_enabled"] != c.want {
			t.Errorf("%s: billing_enabled %v, want %v", c.name, body["billing_enabled"], c.want)
		}
	}
}

// /api/app/config lists the StoreKit products with RIVOLT_BILLING_IOS on only to builds from RIVOLT_APPLE_IAP_MIN_BUILD up.
func TestAppConfigBillingIOSHoldsOnlyFromTheMinBuild(t *testing.T) {
	cfg := &applebill.Transaction{Config: &applebill.Config{BundleID: "dev.rivolt.test", Environment: applebill.EnvProduction,
		Products: map[string]bool{"test.pro.year": true}, MinBuild: 111}}
	d := Deps{Entitlements: entitlements.New(new(sql.DB), entitlements.Config{Billing: true}), AppleIAPTransaction: cfg, BillingIOS: true}
	get := func(build string) string {
		req := httptest.NewRequest(http.MethodGet, "/api/app/config", nil)
		if build != "" {
			req.Header.Set("X-Rivolt-App-Build", build)
		}
		w := httptest.NewRecorder()
		handleAppConfig(d)(w, req)
		return w.Body.String()
	}
	for _, build := range []string{"111", "112"} {
		if b := get(build); !strings.Contains(b, `"iap"`) {
			t.Errorf("build %s was not told the products: %s", build, b)
		}
	}
	for _, build := range []string{"", "110", "abc"} {
		if b := get(build); strings.Contains(b, `"iap"`) {
			t.Errorf("build %q was told the products: %s", build, b)
		}
	}
}
