package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type fakeSessionRevoker struct {
	user, sid uuid.UUID
	calls     int
}

func (f *fakeSessionRevoker) RevokeOwned(_ context.Context, user, sid uuid.UUID) (bool, error) {
	f.calls++
	return user == f.user && sid == f.sid, nil
}

// Revoke ends only a live session of that user; another user's session, or a bad id, is refused.
func TestAdminUserSessionRevoke(t *testing.T) {
	f := &fakeSessionRevoker{user: uuid.New(), sid: uuid.New()}
	r := chi.NewRouter()
	r.Post("/users/{id}/sessions/{sid}/revoke", handleAdminUserSessionRevoke(f))
	post := func(user, sid string) int {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/users/"+user+"/sessions/"+sid+"/revoke", nil))
		return w.Code
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/users/"+f.user.String()+"/sessions/"+f.sid.String()+"/revoke", nil))
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control %q", w.Header().Get("Cache-Control"))
	}
	f.calls = 0
	if c := post(f.user.String(), f.sid.String()); c != 200 {
		t.Fatalf("own session: %d", c)
	}
	if c := post(uuid.NewString(), f.sid.String()); c != 404 {
		t.Fatalf("another user's session: %d", c)
	}
	if c := post("x", f.sid.String()); c != 400 {
		t.Fatalf("bad user id: %d", c)
	}
	if c := post(f.user.String(), "x"); c != 400 {
		t.Fatalf("bad session id: %d", c)
	}
	if f.calls != 2 {
		t.Fatalf("revoker called %d times, want 2 (bad ids never reach it)", f.calls)
	}
}

// The user page's routes are mounted under /api/admin (behind its admin gate), and revoke only when a
// session revoker is given.
func TestAdminUserActivityRoutesMounted(t *testing.T) {
	mounted := func(d Deps) map[string]bool {
		got := map[string]bool{}
		_ = chi.Walk(newAdminTestRouter(t, d).(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			got[method+" "+route] = true
			return nil
		})
		return got
	}
	got := mounted(Deps{})
	for _, want := range []string{"GET /api/admin/users/{id}/timeline", "GET /api/admin/users/{id}/sessions", "GET /api/admin/users/{id}/errors", "GET /api/admin/vehicles", "GET /api/admin/fleet/activity", "GET /api/admin/fleet/errors", "GET /api/admin/fleet/pods", "GET /api/admin/config/deploy"} {
		if !got[want] {
			t.Errorf("%s not mounted", want)
		}
	}
	const revoke = "POST /api/admin/users/{id}/sessions/{sid}/revoke"
	if got[revoke] {
		t.Errorf("%s mounted without a session revoker", revoke)
	}
	if !mounted(Deps{AdminSessionRevoker: &fakeSessionRevoker{}})[revoke] {
		t.Errorf("%s not mounted with a session revoker", revoke)
	}
}
