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
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/adminaudit"
	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/db"
)

// The user page's Timeline merges what the tables already record, newest first, pages with next_before
// without gaps or repeats, holds no location, VIN or money, and never shows another user's rows. Sessions
// lists live ones only, without token or IP.
func TestAdminUserTimelineAndSessions(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	user, err := db.EnsureUser(ctx, pool, "timeline-user")
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.EnsureUser(ctx, pool, "timeline-other")
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	base := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	at := func(h int) time.Time { return base.Add(time.Duration(h) * time.Hour) }
	exec(`UPDATE users SET created_at = $2 WHERE id = $1`, user, at(0))
	exec(`UPDATE users SET created_at = $2 WHERE id = $1`, other, at(0))
	var veh, otherVeh uuid.UUID
	if err := pool.QueryRowContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model, created_at) VALUES ($1, 'tl-1', 'R1T', $2) RETURNING id`, user, at(1)).Scan(&veh); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRowContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model, created_at) VALUES ($1, 'tl-2', 'R1S', $2) RETURNING id`, other, at(1)).Scan(&otherVeh); err != nil {
		t.Fatal(err)
	}
	s1, s2 := uuid.New(), uuid.New()
	exec(`INSERT INTO sessions (id, user_id, token_hash, kind, created_at, last_seen_at, expires_at, ip_address, device_label) VALUES ($1, $2, 'a', 'web', $3, $3, now() + interval '1 day', '10.1.2.3', 'Safari on Mac')`, s1, user, at(2))
	exec(`INSERT INTO sessions (id, user_id, token_hash, kind, created_at, last_seen_at, expires_at, revoked_at) VALUES ($1, $2, 'b', 'app', $3, $3, now() + interval '1 day', now())`, s2, user, at(3))
	exec(`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, distance_mi, source) VALUES ($1, $2, 'd1', $3, $4, 12.5, 'rivian')`, user, veh, at(4), at(4).Add(30*time.Minute))
	exec(`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, distance_mi, source) VALUES ($1, $2, 'd2', $3, $4, 1, 'rivian')`, other, otherVeh, at(4), at(4).Add(time.Minute))
	exec(`INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, energy_added_kwh, source, final_state, cost, currency) VALUES ($1, $2, 'c1', $3, $4, 40.04, 'rivian', 'complete', 12.34, 'USD')`, user, veh, at(5), at(5).Add(2*time.Hour))
	exec(`INSERT INTO imports (user_id, source, filename, started_at, finished_at, error) VALUES ($1, 'electrafi', 'secret-name.csv', $2, $2, 'bad header')`, user, at(6))
	exec(`INSERT INTO admin_audit (actor_user_id, action, target_type, target_id, target_user_id, outcome, at) VALUES ($1, 'user.sync_rivian', 'user', $3, $1, 'ok', $2)`, user, at(7), user.String())
	exec(`UPDATE users SET needs_reauth = true, needs_reauth_at = $2 WHERE id = $1`, user, at(8))

	r := chi.NewRouter()
	r.Get("/users/{id}/timeline", handleAdminUserTimeline(pool))
	r.Get("/users/{id}/sessions", handleAdminUserSessions(pool, true))
	get := func(path string) (int, []byte) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: no no-store", path)
		}
		return w.Code, w.Body.Bytes()
	}
	type page struct {
		Items      []db.TimelineItem `json:"items"`
		NextBefore *string           `json:"next_before"`
	}
	var kinds []string
	path := "/users/" + user.String() + "/timeline?limit=3"
	for i := 0; i < 5; i++ {
		code, body := get(path)
		if code != 200 {
			t.Fatalf("timeline %d %s", code, body)
		}
		var p page
		if err := json.Unmarshal(body, &p); err != nil {
			t.Fatal(err)
		}
		for _, it := range p.Items {
			kinds = append(kinds, it.Kind)
		}
		if p.NextBefore == nil {
			break
		}
		path = "/users/" + user.String() + "/timeline?limit=3&before=" + *p.NextBefore
	}
	want := []string{"reauth_needed", "admin", "import", "charge", "drive", "sign_in", "sign_in", "vehicle_added", "signup"}
	if len(kinds) != len(want) {
		t.Fatalf("kinds %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("kinds %v, want %v", kinds, want)
		}
	}
	_, body := get("/users/" + user.String() + "/timeline")
	for _, leak := range []string{"12.34", "USD", "secret-name", "tl-1", "10.1.2.3", "12.5"} {
		if strings.Contains(string(body), leak) {
			t.Fatalf("timeline holds %q: %s", leak, body)
		}
	}
	if b := string(body); !strings.Contains(b, `"kwh":40`) || !strings.Contains(b, `"failed":true`) || !strings.Contains(b, `"minutes":30`) {
		t.Fatalf("timeline details: %s", body)
	}
	// Equal times across a page boundary: three vehicles added in one transaction at the signup's own
	// time, read two at a time, come out once each and in a stable order.
	tied, err := db.EnsureUser(ctx, pool, "timeline-tied")
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE users SET created_at = $2 WHERE id = $1`, tied, at(0))
	for _, vin := range []string{"tie-1", "tie-2", "tie-3"} {
		exec(`INSERT INTO vehicles (user_id, rivian_vehicle_id, model, created_at) VALUES ($1, $2, 'R2', $3)`, tied, vin, at(0))
	}
	seen := map[string]int{}
	keys := map[string]bool{}
	var order []string
	path = "/users/" + tied.String() + "/timeline?limit=2"
	for i := 0; i < 5; i++ {
		code, body := get(path)
		if code != 200 {
			t.Fatalf("tied timeline %d %s", code, body)
		}
		var p struct {
			Items      []db.TimelineItem `json:"items"`
			NextBefore *string           `json:"next_before"`
		}
		if err := json.Unmarshal(body, &p); err != nil {
			t.Fatal(err)
		}
		for _, it := range p.Items {
			seen[it.Kind]++
			order = append(order, it.Kind)
			keys[it.Kind+"/"+it.Key] = true
		}
		if p.NextBefore == nil {
			break
		}
		if strings.ContainsAny(*p.NextBefore, " +") {
			t.Fatalf("next_before %q is not UTC", *p.NextBefore)
		}
		path = "/users/" + tied.String() + "/timeline?limit=2&before=" + *p.NextBefore
	}
	if len(order) != 4 || len(keys) != 4 || seen["vehicle_added"] != 3 || seen["signup"] != 1 {
		t.Fatalf("tied entries %v, want 3 vehicle_added and 1 signup once each", order)
	}

	if code, _ := get("/users/nope/timeline"); code != 400 {
		t.Fatalf("bad id %d", code)
	}
	for _, bad := range []string{"yesterday~drive~00000000000000000001", "2026-12-06T12:00:00Z~moon~00000000000000000001", "2026-12-06T12:00:00Z~drive~%00", "2026-12-06T12:00:00Z~drive~%C3%28"} {
		if code, _ := get("/users/" + user.String() + "/timeline?before=" + bad); code != 400 {
			t.Fatalf("cursor %q: %d, want 400", bad, code)
		}
	}
	if code, _ := get("/users/" + user.String() + "/timeline?before=2026-12-06T12:00:00Z~drive~x"); code != 400 {
		t.Fatalf("bad before %d", code)
	}

	code, body := get("/users/" + user.String() + "/sessions")
	var sl struct {
		Items     []db.AdminSession `json:"items"`
		CanRevoke bool              `json:"can_revoke"`
	}
	if err := json.Unmarshal(body, &sl); err != nil || code != 200 {
		t.Fatalf("sessions %d %s", code, body)
	}
	if len(sl.Items) != 1 || sl.Items[0].ID != s1 || sl.Items[0].Client != "web" || sl.Items[0].Device != "Safari on Mac" || !sl.CanRevoke {
		t.Fatalf("sessions %+v", sl)
	}
	if b := string(body); strings.Contains(b, "10.1.2.3") || strings.Contains(b, "token") {
		t.Fatalf("sessions leak: %s", body)
	}
}

// Revoke through the audited route: no-store, and the audit row names the session revoked (a uuid only).
func TestAdminUserSessionRevokeIsAudited(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	admin, err := db.EnsureUser(ctx, pool, "revoke-admin")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSessionRevoker{user: uuid.New(), sid: uuid.New()}
	r := chi.NewRouter()
	r.With(adminAudit(adminaudit.New(pool))(auditSpec{action: "user.session_revoke", targetType: "user", idParam: "id", userTarget: true, urlParams: []string{"sid"}})).
		Post("/users/{id}/sessions/{sid}/revoke", handleAdminUserSessionRevoke(f))
	post := func(sid string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/users/"+f.user.String()+"/sessions/"+sid+"/revoke", nil).WithContext(auth.WithUser(ctx, admin))
		r.ServeHTTP(w, req)
		return w
	}
	w := post(strings.ToUpper(f.sid.String()))
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("revoke: %d, Cache-Control %q", w.Code, w.Header().Get("Cache-Control"))
	}
	if w := post("not-a-uuid"); w.Code != 400 {
		t.Fatalf("bad sid: %d", w.Code)
	}
	rows, err := pool.QueryContext(ctx, `SELECT details->>'sid', target_user_id FROM admin_audit WHERE action = 'user.session_revoke' AND actor_user_id = $1 ORDER BY id`, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var sids []string
	for rows.Next() {
		var sid *string
		var target uuid.UUID
		if err := rows.Scan(&sid, &target); err != nil {
			t.Fatal(err)
		}
		if target != f.user {
			t.Fatalf("target %s, want %s", target, f.user)
		}
		if sid == nil {
			sids = append(sids, "")
		} else {
			sids = append(sids, *sid)
		}
	}
	if len(sids) != 2 || sids[0] != f.sid.String() || sids[1] != "" {
		t.Fatalf("audited sids %q, want [%s, none]", sids, f.sid)
	}
}

// Errors: the reauth gate with its reason, failed imports only (newest first, no file name, long errors
// cut), the receipts sync state, and 404 for an unknown user.
func TestAdminUserErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	user, err := db.EnsureUser(ctx, pool, "errors-user")
	if err != nil {
		t.Fatal(err)
	}
	quiet, err := db.EnsureUser(ctx, pool, "errors-quiet")
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	exec(`UPDATE users SET needs_reauth = true, needs_reauth_reason = 'refresh token rejected', needs_reauth_at = $2 WHERE id = $1`, user, now)
	// 22 failed imports, newest first: a 1000 × "é" error, one undone, 19 more, and the oldest, which
	// falls past the 20 shown.
	exec(`INSERT INTO imports (user_id, source, filename, started_at, error) VALUES ($1, 'electrafi', 'private-file.csv', $2, $3)`, user, now.Add(-time.Hour), strings.Repeat("é", 1000))
	exec(`INSERT INTO imports (user_id, source, filename, started_at, error, undone_at) VALUES ($1, 'teslafi', 'other.csv', $2, 'bad header', now())`, user, now.Add(-2*time.Hour))
	for i := 3; i <= 21; i++ {
		exec(`INSERT INTO imports (user_id, source, filename, started_at, error) VALUES ($1, 'electrafi', 'f.csv', $2, 'bad row')`, user, now.Add(-time.Duration(i)*time.Hour))
	}
	exec(`INSERT INTO imports (user_id, source, filename, started_at, error) VALUES ($1, 'electrafi', 'oldest.csv', $2, 'the oldest')`, user, now.Add(-30*time.Hour))
	exec(`INSERT INTO imports (user_id, source, filename, started_at) VALUES ($1, 'electrafi', 'fine.csv', $2)`, user, now)
	exec(`INSERT INTO rivian_receipt_sync (user_id, last_attempt_at, last_error) VALUES ($1, $2, 'upstream 503')`, user, now)

	r := chi.NewRouter()
	r.Get("/users/{id}/errors", handleAdminUserErrors(pool))
	get := func(id string) (int, string) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/users/"+id+"/errors", nil))
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("no no-store")
		}
		return w.Code, w.Body.String()
	}
	code, body := get(user.String())
	if code != 200 {
		t.Fatalf("errors %d %s", code, body)
	}
	var e db.AdminUserErrors
	if err := json.Unmarshal([]byte(body), &e); err != nil {
		t.Fatal(err)
	}
	if !e.Reauth.Needed || e.Reauth.Reason != "refresh token rejected" || e.Reauth.At == nil {
		t.Fatalf("reauth %+v", e.Reauth)
	}
	if len(e.FailedImports) != 20 {
		t.Fatalf("failed imports %d, want the newest 20", len(e.FailedImports))
	}
	for _, f := range e.FailedImports {
		if f.Error == "the oldest" {
			t.Fatal("the oldest failed import is shown; only the newest 20 are")
		}
	}
	long := e.FailedImports[0].Error
	if !utf8.ValidString(long) || utf8.RuneCountInString(long) != 300 || !strings.HasPrefix(long, "éé") {
		t.Fatalf("long error: valid %v, %d characters", utf8.ValidString(long), utf8.RuneCountInString(long))
	}
	if f := e.FailedImports[1]; f.Error != "bad header" || !f.Undone || e.FailedImports[0].Undone {
		t.Fatalf("undone: %+v / %+v", e.FailedImports[0], f)
	}
	if e.Receipts == nil || e.Receipts.LastError != "upstream 503" || e.Receipts.LastSuccessAt != nil {
		t.Fatalf("receipts %+v", e.Receipts)
	}
	if strings.Contains(body, ".csv") {
		t.Fatalf("a file name leaked: %s", body)
	}
	code, body = get(quiet.String())
	if code != 200 || !strings.Contains(body, `"failed_imports":[]`) || strings.Contains(body, "receipts") || strings.Contains(body, `"needed":true`) {
		t.Fatalf("quiet user %d %s", code, body)
	}
	if code, _ := get(uuid.NewString()); code != 404 {
		t.Fatalf("unknown user %d", code)
	}
	if code, _ := get("nope"); code != 400 {
		t.Fatalf("bad id %d", code)
	}
}
