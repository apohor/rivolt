//go:build integration

package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/idp"
	"github.com/apohor/rivolt/internal/signuprequests"
	"github.com/apohor/rivolt/internal/signupsource"
)

// refusingIdP refuses account creation while refuse is set.
type refusingIdP struct{ refuse bool }

func (p *refusingIdP) Enabled() bool { return true }
func (p *refusingIdP) CreateUser(context.Context, idp.CreateRequest) error {
	if p.refuse {
		return errors.New("password rejected")
	}
	return nil
}
func (p *refusingIdP) CreateUserGeneratePassword(context.Context, idp.CreateRequest) (string, error) {
	return "", errors.New("unused")
}
func (p *refusingIdP) DeleteUser(context.Context, string) error { return nil }

// A token sign-up is counted once, after the IdP account exists: a refused IdP create removes the row and leaves the token for a retry,
// and those tries count nothing. The counted signup carries the client and source the row stored.
func TestTokenSignupCountedOnceAfterIdP(t *testing.T) {
	ctx, pool := openGateDB(t)
	cleanUsers(t, ctx, pool)
	if _, err := pool.ExecContext(ctx, `DELETE FROM signup_requests`); err != nil {
		t.Fatal(err)
	}
	var seen []signupsource.Info
	db.SignupObserver = func(_ context.Context, _ uuid.UUID, i signupsource.Info) { seen = append(seen, i) }
	defer func() { db.SignupObserver = nil }()

	store := signuprequests.New(pool)
	req, err := store.Create(ctx, "retry@example.com", "")
	if err != nil {
		t.Fatal(err)
	}
	row, err := store.ApproveWithToken(ctx, req.ID, uuid.Nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	p := &refusingIdP{refuse: true}
	h := handleSignup(pool, store, p, nil, nil, nil, func(context.Context) (bool, error) { return true, nil })
	call := func() int {
		r := httptest.NewRequest("POST", "/api/signup", strings.NewReader(`{"signup_token":"`+*row.SignupToken+`","password":"Correct-Horse-9-Battery!"}`))
		r.Header.Set("User-Agent", "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) Mobile/15E148")
		r.AddCookie(&http.Cookie{Name: signupsource.CookieName, Value: "reddit"})
		rec := httptest.NewRecorder()
		h(rec, r)
		return rec.Code
	}
	for i := 0; i < 2; i++ {
		if code := call(); code != http.StatusBadGateway {
			t.Fatalf("refused try %d = %d, want 502", i, code)
		}
	}
	if len(seen) != 0 {
		t.Fatalf("refused tries counted: %+v", seen)
	}
	p.refuse = false
	if code := call(); code != http.StatusCreated {
		t.Fatalf("signup = %d, want 201", code)
	}
	want := signupsource.Info{Client: signupsource.ClientWebMobile, Source: "reddit"}
	if len(seen) != 1 || seen[0] != want {
		t.Errorf("counted %+v, want once %+v", seen, want)
	}
}
