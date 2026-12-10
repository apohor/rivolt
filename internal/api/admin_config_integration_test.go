//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	r.Get("/config/history/{audit_id}", handleAdminConfigHistory(fs))
	auditStore := adminaudit.New(pool)
	r.Get("/audit", handleAdminAuditList(auditStore))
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
	// null is not a value (it would be stored as {} with no summary).
	if w := do("PUT", "/config/flags/dcfc_auto_network", `{"value":null}`); w.Code != 400 {
		t.Fatalf("null value: %d %s", w.Code, w.Body)
	}
	// A vehicle Rivolt knows is accepted, and an unknown user id is refused
	// (users are checked by uuid, on the primary key).
	if _, err := pool.ExecContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model) VALUES ($1, '01-000000045', 'R1S')`, someone); err != nil {
		t.Fatal(err)
	}
	if w := do("PUT", "/config/flags/sleep_safe_vehicles", `{"value":{"vehicles":["01-000000045"]}}`); w.Code != 200 {
		t.Fatalf("known vehicle: %d %s", w.Code, w.Body)
	}
	if !fs.SleepSafe().Covers("01-000000045") {
		t.Fatal("saved sleep-safe vehicle not in the cache")
	}
	const nobody = "00000000-0000-4000-8000-000000000099"
	if w := do("PUT", "/config/flags/dcfc_auto_network", `{"value":{"users":["`+nobody+`"]}}`); w.Code != 400 || !strings.Contains(w.Body.String(), nobody) {
		t.Fatalf("unknown user: %d %s", w.Code, w.Body)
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

	// Revert: each successful change kept its full before and after, keyed by its audit row; refused
	// attempts kept nothing. The audit list marks exactly the reverted-able rows.
	var ids []int64
	if err := func() error {
		rs, err := pool.QueryContext(ctx, `SELECT id FROM admin_audit WHERE action = 'flag.rivian_receipts' ORDER BY id`)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var id int64
			if err := rs.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rs.Err()
	}(); err != nil {
		t.Fatal(err)
	}
	var hist int
	if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM flag_history WHERE name = 'rivian_receipts'`).Scan(&hist); err != nil || hist != 2 {
		t.Fatalf("flag_history rows %d (%v), want 2", hist, err)
	}
	type histBody struct {
		Name          string          `json:"name"`
		BeforeMissing bool            `json:"before_missing"`
		Before        json.RawMessage `json:"before_effective"`
		Item          struct {
			UpdatedAt string `json:"updated_at"`
		} `json:"item"`
	}
	get := func(id int64) (int, histBody) {
		w := do("GET", "/config/history/"+strconv.FormatInt(id, 10), "")
		var b histBody
		_ = json.Unmarshal(w.Body.Bytes(), &b)
		return w.Code, b
	}
	// The first change made the row: the value before is the default, read from nothing.
	if code, b := get(ids[0]); code != 200 || !b.BeforeMissing || b.Name != "rivian_receipts" || strings.Contains(string(b.Before), someone.String()) {
		t.Fatalf("history of the first change: %d %+v", code, b)
	}
	// The third went from one user to everyone: its before names that user, in full.
	code, b := get(ids[2])
	if code != 200 || b.BeforeMissing || !strings.Contains(string(b.Before), someone.String()) {
		t.Fatalf("history of the third change: %d %+v", code, b)
	}
	// A refused attempt has nothing to revert.
	if code, _ := get(ids[1]); code != http.StatusNotFound {
		t.Fatalf("history of a 409: %d", code)
	}
	// Putting it back goes through the same versioned route and is recorded as a revert.
	if w := do("PUT", "/config/flags/rivian_receipts", `{"value":`+string(b.Before)+`,"if_updated_at":"`+b.Item.UpdatedAt+`","revert_of":`+strconv.FormatInt(ids[2], 10)+`}`); w.Code != 200 {
		t.Fatalf("revert: %d %s", w.Code, w.Body)
	}
	if fs.RivianReceipts().All || !fs.RivianReceipts().Enabled(someone.String()) {
		t.Fatalf("revert not applied: %+v", fs.RivianReceipts())
	}
	var revertOf float64
	if err := pool.QueryRowContext(ctx, `SELECT (details->>'revert_of')::float8 FROM admin_audit WHERE action = 'flag.rivian_receipts' ORDER BY id DESC LIMIT 1`).Scan(&revertOf); err != nil || int64(revertOf) != ids[2] {
		t.Fatalf("revert_of %v (%v), want %d", revertOf, err, ids[2])
	}
	w = do("GET", "/audit?action=flag.rivian_receipts", "")
	var al struct {
		Items []struct {
			ID         int64 `json:"id"`
			Revertible bool  `json:"revertible"`
		} `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &al); err != nil || len(al.Items) != 5 {
		t.Fatalf("audit list: %v %s", err, w.Body)
	}
	for _, row := range al.Items {
		want := row.ID != ids[1] && row.ID != ids[3]
		if row.Revertible != want {
			t.Fatalf("row %d revertible %v, want %v", row.ID, row.Revertible, want)
		}
	}
	// A revert must name a change to the same setting.
	if w := do("PUT", "/config/flags/dcfc_auto_network", `{"value":{},"revert_of":`+strconv.FormatInt(ids[2], 10)+`}`); w.Code != 400 {
		t.Fatalf("revert_of naming another setting: %d %s", w.Code, w.Body)
	}

	// Purge drops the kept values with their audit rows, by the audit row: a history row is written a moment
	// after its audit row, so here the audit row is just past the cutoff and its history just inside it.
	cutoff := `now() - interval '730 days'`
	if _, err := pool.ExecContext(ctx, `UPDATE admin_audit SET at = `+cutoff+` - interval '500 milliseconds' WHERE id = $1;`, ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `UPDATE flag_history SET at = `+cutoff+` + interval '500 milliseconds' WHERE audit_id = $1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	if n, err := auditStore.Purge(ctx); err != nil || n != 1 {
		t.Fatalf("purge %d (%v), want 1 audit row", n, err)
	}
	if code, _ := get(ids[0]); code != http.StatusNotFound {
		t.Fatalf("history of a purged audit row still served: %d", code)
	}
	if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM flag_history WHERE audit_id = $1`, ids[0]).Scan(&hist); err != nil || hist != 0 {
		t.Fatalf("history of a purged audit row kept: %d (%v)", hist, err)
	}
	if code, _ := get(ids[2]); code != 200 {
		t.Fatalf("history of a kept audit row: %d", code)
	}
}

// The history row and the flag change are one write: if the history can't be written, the flag is not
// changed either (moving the insert after the commit fails this).
func TestAdminConfigHistoryIsAtomicWithTheChange(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	fs, err := flags.OpenStore(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	at, err := fs.SetIfUnchanged(ctx, flags.RivianReceiptsName, json.RawMessage(`{"all":true}`), "a", time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	// History for audit row 4242 already exists, so writing it again fails.
	if _, err := pool.ExecContext(ctx, `INSERT INTO flag_history (audit_id, name, after) VALUES (4242, 'x', '{}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.SetIfUnchanged(ctx, flags.RivianReceiptsName, json.RawMessage(`{}`), "b", at, 4242); err == nil {
		t.Fatal("the write succeeded although its history could not be written")
	}
	rows, err := fs.Rows(ctx, []string{flags.RivianReceiptsName})
	if err != nil {
		t.Fatal(err)
	}
	got := rows[flags.RivianReceiptsName]
	if !got.UpdatedAt.Equal(at) || got.UpdatedBy != "a" || !strings.Contains(string(got.Value), "true") {
		t.Fatalf("the flag changed without its history: %+v", got)
	}
	if !fs.RivianReceipts().All {
		t.Fatal("the cache moved without the write")
	}
}

// A stored value the admin route would refuse still reads the way the code
// reads it, and one that doesn't decode at all can't stop the other flags
// (the kill switch included) from refreshing.
func TestAdminConfigShowsWhatTheCodeReads(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	admin, err := db.EnsureUser(ctx, pool, "config-reads-admin")
	if err != nil {
		t.Fatal(err)
	}
	fs, err := flags.OpenStore(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Written over psql, the way these flags were set before the admin page.
	for name, v := range map[string]string{
		flags.RivianReceiptsName: `{"all":true,"note":"x"}`, // unknown key: the code reads it as on for everyone
		flags.SleepSafeName:      `{"all":"yes"}`,           // doesn't decode: off
		flags.KillSwitchName:     `{"paused":true}`,
	} {
		if _, err := pool.ExecContext(ctx, `INSERT INTO flags (name, value, updated_by) VALUES ($1, $2::jsonb, 'psql') ON CONFLICT (name) DO UPDATE SET value = EXCLUDED.value`, name, v); err != nil {
			t.Fatal(err)
		}
	}
	// Any write refreshes the cache; the undecodable sleep-safe row must not stop it.
	if _, err := fs.SetIfUnchanged(ctx, flags.DCFCAutoNetworkName, json.RawMessage(`{"all":true}`), admin.String(), time.Time{}, 0); err != nil {
		t.Fatal(err)
	}
	if !fs.KillSwitch().Paused || !fs.RivianReceipts().Enabled(admin.String()) || !fs.DCFCAutoNetwork().All {
		t.Fatalf("refresh stalled: kill %+v receipts %+v dcfc %+v", fs.KillSwitch(), fs.RivianReceipts(), fs.DCFCAutoNetwork())
	}
	if fs.SleepSafe().All {
		t.Fatal("an undecodable sleep-safe row must read as off")
	}

	w := httptest.NewRecorder()
	handleAdminConfigGet(fs)(w, httptest.NewRequest(http.MethodGet, "/config", nil))
	var list struct {
		Items []struct {
			Name      string          `json:"name"`
			Effective json.RawMessage `json:"effective"`
			Malformed bool            `json:"malformed"`
			Warnings  []string        `json:"warnings"`
		} `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, it := range list.Items {
		switch it.Name {
		case flags.RivianReceiptsName:
			if it.Malformed || !strings.Contains(string(it.Effective), `"all":true`) || len(it.Warnings) != 1 {
				t.Fatalf("receipts on for everyone must show on, with a warning: %+v %s", it, it.Effective)
			}
		case flags.SleepSafeName:
			if !it.Malformed || strings.Contains(string(it.Effective), `"all":true`) {
				t.Fatalf("undecodable sleep-safe must show malformed and off: %+v %s", it, it.Effective)
			}
		}
	}
	// The audit's before is the value as read: on for everyone, not just "malformed".
	e, _ := adminconfig.Find(flags.RivianReceiptsName)
	if b := configAuditSpec(fs, e).beforeCtx(ctx); b["all"] != true || b["malformed"] != nil {
		t.Fatalf("audit before %v", b)
	}
}

// Saving each of the six settings that had their own page, through the registry route, writes the audit
// action and target the old page wrote, and the change is revertible from that row.
func TestAdminConfigFormerPagesAuditUnderOldNames(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	admin, err := db.EnsureUser(ctx, pool, "config-admin-oldnames")
	if err != nil {
		t.Fatal(err)
	}
	fs, err := flags.OpenStore(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	audit := adminAudit(adminaudit.New(pool))
	r := chi.NewRouter()
	for _, e := range adminconfig.Entries {
		if e.Editable {
			r.With(audit(configAuditSpec(fs, e))).Put("/config/flags/"+e.Name, handleAdminConfigFlagPut(fs, dbRefChecker(pool), e))
		}
	}
	cases := []struct{ name, value, old string }{
		{flags.KillSwitchName, `{"paused":false,"reason":"audit name check"}`, "kill_switch"},
		{flags.TripPlannerEnabledName, `{"enabled":true}`, "trip_planner"},
		{flags.SignupCapName, `{"limit":500}`, "signup_cap"},
		{flags.AICallCapName, `{"daily_limit":40}`, "ai_call_cap"},
		{flags.StatementEmailName, `{"all":true}`, "statement_email"},
		{flags.LiveDestinationName, `{"all":false}`, "live_destination"},
	}
	for _, c := range cases {
		rows, err := fs.Rows(ctx, []string{c.name})
		if err != nil {
			t.Fatal(err)
		}
		ver := ""
		if !rows[c.name].Missing {
			ver = rows[c.name].UpdatedAt.Format(time.RFC3339Nano)
		}
		body := `{"value":` + c.value + `,"if_updated_at":"` + ver + `","confirm":"` + c.name + `"}`
		req := httptest.NewRequest("PUT", "/config/flags/"+c.name, strings.NewReader(body)).WithContext(auth.WithUser(ctx, admin))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", c.name, w.Code, w.Body)
		}
		var action, target string
		var id int64
		if err := pool.QueryRowContext(ctx, `SELECT id, action, target_id FROM admin_audit WHERE actor_user_id = $1 ORDER BY id DESC LIMIT 1`, admin).Scan(&id, &action, &target); err != nil {
			t.Fatal(err)
		}
		if action != "flag."+c.old || target != c.old {
			t.Fatalf("%s audited as %s / %s, want flag.%s / %s", c.name, action, target, c.old, c.old)
		}
		var n int
		if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM flag_history WHERE audit_id = $1 AND name = $2`, id, c.name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s: history row for audit %d: %d (%v)", c.name, id, n, err)
		}
	}
}
