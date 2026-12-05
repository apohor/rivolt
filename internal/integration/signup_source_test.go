//go:build integration

package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/signupsource"
)

// Signup source (migration 0130): a tagged signup stores its client and source on the new account and is reported to SignupObserver
// once; a repeat sign-in changes nothing; an untagged insert (admin create) stays unknown and isn't reported; Do Not Track stores
// unknown; the active-user counts read sessions by kind.
func TestSignupSource(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, startPostgres(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	var seen []signupsource.Info
	db.SignupObserver = func(_ context.Context, _ uuid.UUID, i signupsource.Info) { seen = append(seen, i) }
	defer func() { db.SignupObserver = nil }()
	stored := func(uid uuid.UUID) signupsource.Info {
		t.Helper()
		var i signupsource.Info
		if err := pool.QueryRowContext(ctx, `SELECT signup_client, signup_source FROM users WHERE id = $1`, uid).Scan(&i.Client, &i.Source); err != nil {
			t.Fatal(err)
		}
		return i
	}

	app := signupsource.Info{Client: "ios_app", Source: "reddit"}
	uid, err := db.EnsureUserVerified(signupsource.With(ctx, app), pool, "src-app", "a@x.test", "A", true)
	if err != nil {
		t.Fatal(err)
	}
	// A later sign-in from a computer keeps what the signup recorded.
	if _, err := db.EnsureUserVerified(signupsource.With(ctx, signupsource.Info{Client: "web_desktop", Source: "google"}), pool, "src-app", "a@x.test", "A", true); err != nil {
		t.Fatal(err)
	}
	if got := stored(uid); got != app {
		t.Errorf("stored %+v, want %+v", got, app)
	}
	if len(seen) != 1 || seen[0] != app {
		t.Errorf("observer saw %+v, want once %+v", seen, app)
	}

	dnt, err := db.EnsureUserVerified(db.WithDoNotTrack(signupsource.With(ctx, app)), pool, "src-dnt", "d@x.test", "D", true)
	if err != nil {
		t.Fatal(err)
	}
	if got := stored(dnt); got != (signupsource.Info{Client: "unknown", Source: "unknown"}) {
		t.Errorf("Do Not Track stored %+v", got)
	}

	tok, err := db.CreateUser(signupsource.With(ctx, signupsource.Info{Client: "web_mobile", Source: "discord"}), pool, "src-token", "t@x.test", "T", "user")
	if err != nil {
		t.Fatal(err)
	}
	if got := stored(tok); got != (signupsource.Info{Client: "web_mobile", Source: "discord"}) {
		t.Errorf("token signup stored %+v", got)
	}
	n := len(seen)
	admin, err := db.CreateUser(ctx, pool, "src-admin", "ad@x.test", "Ad", "user")
	if err != nil {
		t.Fatal(err)
	}
	if got := stored(admin); got != (signupsource.Info{Client: "unknown", Source: "unknown"}) || len(seen) != n {
		t.Errorf("admin create stored %+v, observer calls %d -> %d", got, n, len(seen))
	}

	// Active users: one app user seen now, one web user seen 3 days ago, the demo account never counted.
	demo, err := db.EnsureUserFull(ctx, pool, db.DemoUsername, "", "Demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []struct {
		uid  uuid.UUID
		kind string
		ago  string
	}{{uid, "app", "1 minute"}, {tok, "web", "3 days"}, {demo, "web", "1 minute"}} {
		if _, err := pool.ExecContext(ctx, `INSERT INTO sessions (id, user_id, token_hash, kind, expires_at, last_seen_at)
			VALUES (gen_random_uuid(), $1, gen_random_bytes(16), $2, now() + interval '30 days', now() - $3::interval)`, s.uid, s.kind, s.ago); err != nil {
			t.Fatal(err)
		}
	}
	a, err := db.ReadActiveUsers(ctx, pool, demo)
	if err != nil {
		t.Fatal(err)
	}
	want := map[[2]string]int{
		{"1d", "app"}: 1, {"1d", "web"}: 0, {"1d", "any"}: 1,
		{"7d", "app"}: 1, {"7d", "web"}: 1, {"7d", "any"}: 2,
		{"30d", "app"}: 1, {"30d", "web"}: 1, {"30d", "any"}: 2,
	}
	for k, v := range want {
		if a[k] != v {
			t.Errorf("active %v = %d, want %d", k, a[k], v)
		}
	}
}
