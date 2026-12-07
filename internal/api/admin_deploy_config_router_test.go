package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/db"
)

// GET /api/admin/config/deploy and /api/admin/fleet/pods are behind every admin gate, through New(): 404
// where the admin surface is off (the public host), 401 with no session, 403
// for a signed-in user who isn't an admin, and on the admin host 403 without a
// valid Access JWT (401 with one and no session: the route exists).
func TestAdminDeployConfigIsAdminOnly(t *testing.T) {
	for _, path := range []string{"/api/admin/config/deploy", "/api/admin/fleet/pods"} {
		t.Run(path, func(t *testing.T) { adminOnlyRoute(t, path) })
	}
}

func adminOnlyRoute(t *testing.T, path string) {
	get := func(h http.Handler, c *http.Cookie) int {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if got := get(newAdminTestRouter(t, Deps{AdminDisabled: true}), nil); got != http.StatusNotFound {
		t.Errorf("public host (admin surface off) = %d, want 404", got)
	}

	svc, err := auth.New(auth.Config{UserIDFor: db.UserIDFor, SecureCookie: false})
	if err != nil {
		t.Fatal(err)
	}
	pub := New(Deps{Auth: svc, AuthEnforced: true})
	if got := get(pub, nil); got != http.StatusUnauthorized {
		t.Errorf("no session = %d, want 401", got)
	}
	rec := httptest.NewRecorder()
	if err := svc.IssueSession(rec, httptest.NewRequest(http.MethodGet, "/", nil), uuid.New()); err != nil {
		t.Fatal(err)
	}
	cs := rec.Result().Cookies()
	if len(cs) == 0 {
		t.Fatal("no session cookie issued")
	}
	if got := get(pub, cs[0]); got != http.StatusForbidden {
		t.Errorf("signed in, not an admin = %d, want 403", got)
	}

	a := newAccessRig(t)
	if got := a.get(path, ""); got != http.StatusForbidden {
		t.Errorf("admin host without an Access JWT = %d, want 403", got)
	}
	if got := a.get(path, a.jwt(t, nil)); got != http.StatusUnauthorized {
		t.Errorf("admin host, valid JWT, no session = %d, want 401", got)
	}
}
