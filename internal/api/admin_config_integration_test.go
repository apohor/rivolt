//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/apohor/rivolt/internal/adminaudit"
	"github.com/apohor/rivolt/internal/adminconfig"
	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/flags"
)

// The registry routes against real Postgres: a change is stored canonical with
// its version, read back by the running flag cache, refused with 409 on a
// stale version, refused for ids Rivolt does not know, and audited with a
// before/after summary of counts.
func TestAdminConfigEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	admin, err := db.EnsureUser(ctx, pool, "config-admin")
	if err != nil {
		t.Fatal(err)
	}
	someone, err := db.EnsureUser(ctx, pool, "config-someone")
	if err != nil {
		t.Fatal(err)
	}
	fs, err := flags.OpenStore(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	audit := adminAudit(adminaudit.New(pool))
	r := chi.NewRouter()
	r.Get("/config", handleAdminConfigGet(fs))
	for _, e := range adminconfig.Entries {
		if e.Editable {
			r.With(audit(configAuditSpec(fs, e))).Put("/config/flags/"+e.Name, handleAdminConfigFlagPut(fs, dbRefChecker(pool), e))
		}
	}
	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(auth.WithUser(ctx, admin))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	version := func(name string) string {
		rows, err := fs.Rows(ctx, []string{name})
		if err != nil {
			t.Fatal(err)
		}
		if rows[name].Missing {
			return ""
		}
		return rows[name].UpdatedAt.Format(time.RFC3339Nano)
	}

	// First write: no row yet.
	if w := do("PUT", "/config/flags/rivian_receipts", `{"value":{"users":["`+someone.String()+`"]},"if_updated_at":""}`); w.Code != 200 {
		t.Fatalf("first write: %d %s", w.Code, w.Body)
	}
	if !fs.RivianReceipts().Enabled(someone.String()) || fs.RivianReceipts().Enabled(admin.String()) {
		t.Fatal("the flag cache did not pick up the change")
	}
	v1 := version("rivian_receipts")

	// Stale: a write still holding "no row" is refused, the stored value stays.
	if w := do("PUT", "/config/flags/rivian_receipts", `{"value":{"all":true},"if_updated_at":""}`); w.Code != http.StatusConflict {
		t.Fatalf("stale write: %d %s", w.Code, w.Body)
	}
	// Current version, JSON round trip of the timestamp included.
	if w := do("PUT", "/config/flags/rivian_receipts", `{"value":{"all":true},"if_updated_at":"`+v1+`"}`); w.Code != 200 {
		t.Fatalf("versioned write: %d %s", w.Code, w.Body)
	}
	if !fs.RivianReceipts().All {
		t.Fatal("all not applied")
	}
	if w := do("PUT", "/config/flags/rivian_receipts", `{"value":{},"if_updated_at":"`+v1+`"}`); w.Code != http.StatusConflict {
		t.Fatalf("old version reused: %d %s", w.Code, w.Body)
	}

	// Unknown ids are refused before anything is written.
	if w := do("PUT", "/config/flags/sleep_safe_vehicles", `{"value":{"vehicles":["01-000000044"]}}`); w.Code != 400 || !strings.Contains(w.Body.String(), "01-000000044") {
		t.Fatalf("unknown vehicle: %d %s", w.Code, w.Body)
	}
	if version("sleep_safe_vehicles") != "" {
		t.Fatal("refused write stored a row")
	}

	// The listing shows the stored value and version.
	w := do("GET", "/config", "")
	var list struct {
		Items []struct {
			Name      string          `json:"name"`
			Value     json.RawMessage `json:"value"`
			UpdatedAt *time.Time      `json:"updated_at"`
			UpdatedBy string          `json:"updated_by"`
		} `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range list.Items {
		if it.Name == "rivian_receipts" {
			found = true
			if string(it.Value) != `{"all": true}` && string(it.Value) != `{"all":true}` {
				t.Fatalf("value %s", it.Value)
			}
			if it.UpdatedAt == nil || it.UpdatedBy != admin.String() {
				t.Fatalf("version %v by %q", it.UpdatedAt, it.UpdatedBy)
			}
		}
	}
	if !found {
		t.Fatal("rivian_receipts not listed")
	}

	// Audit: one row per attempt, counts only.
	rows, err := pool.QueryContext(ctx, `SELECT details, status FROM admin_audit WHERE action = 'flag.rivian_receipts' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var details []map[string]any
	var statuses []int
	for rows.Next() {
		var raw []byte
		var st int
		if err := rows.Scan(&raw, &st); err != nil {
			t.Fatal(err)
		}
		var d map[string]any
		_ = json.Unmarshal(raw, &d)
		details = append(details, d)
		statuses = append(statuses, st)
	}
	if len(details) != 4 {
		t.Fatalf("audit rows %d, want 4", len(details))
	}
	if statuses[0] != 200 || statuses[1] != 409 || statuses[2] != 200 || statuses[3] != 409 {
		t.Fatalf("statuses %v", statuses)
	}
	if details[0]["users_count"] != float64(1) || details[0]["before_users_count"] != float64(0) || details[2]["all"] != true || details[2]["before_users_count"] != float64(1) {
		t.Fatalf("details %v", details)
	}
	for _, d := range details {
		for k, v := range d {
			if s, ok := v.(string); ok && strings.Contains(s, someone.String()) {
				t.Fatalf("audit kept a user id under %s", k)
			}
		}
	}
}
