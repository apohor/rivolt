//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/flags"
)

// GET /api/admin/users pages (limit, cursor), looks up ids, and refuses bad
// parameters; the first page carries the counts.
func TestAdminUsersList_Params(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pool, err := db.Open(ctx, crossTenantDSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	for _, n := range []string{"list-a", "list-b", "list-c"} {
		if _, err := db.EnsureUser(ctx, pool, n); err != nil {
			t.Fatal(err)
		}
	}
	fs, err := flags.OpenStore(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := handleAdminUsersList(pool, fs)
	get := func(q string) (int, map[string]json.RawMessage) {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodGet, "/api/admin/users"+q, nil))
		var m map[string]json.RawMessage
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		return w.Code, m
	}
	code, m := get("?limit=2")
	var users []db.AdminUserRow
	var cursor string
	var counts db.AdminUserCounts
	_ = json.Unmarshal(m["users"], &users)
	_ = json.Unmarshal(m["next_cursor"], &cursor)
	_ = json.Unmarshal(m["counts"], &counts)
	if code != 200 || len(users) != 2 || cursor == "" || counts.All != 3 {
		t.Fatalf("first page: %d users=%d cursor=%q counts=%+v", code, len(users), cursor, counts)
	}
	code, m = get("?limit=2&cursor=" + cursor)
	users = nil
	_ = json.Unmarshal(m["users"], &users)
	if _, ok := m["next_cursor"]; code != 200 || len(users) != 1 || ok || m["counts"] != nil {
		t.Fatalf("last page: %d %v", code, m)
	}
	code, m = get("?ids=" + users[0].ID.String())
	users = nil
	_ = json.Unmarshal(m["users"], &users)
	if code != 200 || len(users) != 1 {
		t.Fatalf("ids: %d %v", code, m)
	}
	for _, q := range []string{"?limit=0", "?limit=201", "?limit=x", "?cursor=junk", "?ids=nope"} {
		if code, _ := get(q); code != http.StatusBadRequest {
			t.Fatalf("%s: %d", q, code)
		}
	}
}
