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
