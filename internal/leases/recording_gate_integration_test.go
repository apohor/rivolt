//go:build integration

package leases_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/entitlements"
	"github.com/apohor/rivolt/internal/leases"
	"github.com/apohor/rivolt/internal/recordgate"
)

// pauseUser makes an account created after the switch whose trial and grace are over: paused. The account is created 50 days ago and its first
// truck row is as old, so the 30-day trial ended 20 days ago and the 7-day grace 13.
func pauseUser(ctx context.Context, t *testing.T, pool *sql.DB, name string) {
	t.Helper()
	if _, err := pool.ExecContext(ctx, `UPDATE users SET created_at = now() - interval '50 days' WHERE username = $1`, name); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `UPDATE vehicles SET created_at = now() - interval '50 days' WHERE user_id = (SELECT id FROM users WHERE username = $1)`, name); err != nil {
		t.Fatal(err)
	}
}

func addSession(ctx context.Context, t *testing.T, pool *sql.DB, name string) {
	t.Helper()
	if _, err := pool.ExecContext(ctx, `INSERT INTO user_secrets (user_id, name, ciphertext, kek_id) SELECT id, 'rivian.session', '\x00'::bytea, 'k' FROM users WHERE username = $1`, name); err != nil {
		t.Fatal(err)
	}
}

// A paused account's group is not a candidate, so no pod holds it and its vehicle is not subscribable; a shared truck stays while one member
// is allowed; subscribing brings the group back on the next pass. Nothing is gated with the model off. Two pods: exactly one holds each group.
func TestRecordingGate_PausedGroupsAreNotHeld(t *testing.T) {
	pool := setup(t)
	ctx := context.Background()
	// P: paused, alone. Q: in its trial, alone. X (paused) and Y (trial) share one truck. Z: paused, with a stripe subscription later.
	seedUserVehicles(ctx, t, pool, "rg-p", "rg-veh-p")
	seedUserVehicles(ctx, t, pool, "rg-q", "rg-veh-q")
	seedUserVehicles(ctx, t, pool, "rg-x", "rg-veh-shared")
	seedUserVehicles(ctx, t, pool, "rg-y", "rg-veh-shared")
	seedUserVehicles(ctx, t, pool, "rg-z", "rg-veh-z")
	for _, n := range []string{"rg-p", "rg-q", "rg-x", "rg-y", "rg-z"} {
		addSession(ctx, t, pool, n)
	}
	pauseUser(ctx, t, pool, "rg-p")
	pauseUser(ctx, t, pool, "rg-x")
	pauseUser(ctx, t, pool, "rg-z")

	// held: a pod holds the user's group (a group is keyed by its smallest member id).
	held := func(user string) bool {
		var ok bool
		if err := pool.QueryRowContext(ctx, `
			WITH mem AS (
			    SELECT u.id FROM users u WHERE u.username = $1
			    UNION
			    SELECT v2.user_id FROM vehicles v1 JOIN vehicles v2 ON v2.rivian_vehicle_id = v1.rivian_vehicle_id JOIN users u ON u.id = v1.user_id WHERE u.username = $1)
			SELECT EXISTS (SELECT 1 FROM account_leases a WHERE a.pod_id IS NOT NULL AND a.expires_at > now() AND a.group_id::text = (SELECT min(id::text) FROM mem))`, user).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}

	a, b := leadStore(t, pool, "pod-rg-a"), leadStore(t, pool, "pod-rg-b")

	// Model off: every group with a session is held, paused or not.
	recordgate.Set("")
	for i := 0; i < 4; i++ {
		passRetire(ctx, t, a)
		passRetire(ctx, t, b)
	}
	for _, n := range []string{"rg-p", "rg-q", "rg-x", "rg-z"} {
		if !held(n) {
			t.Errorf("model off: %s's group is not held", n)
		}
	}

	// Model on: the gate is the policy's SQL over the users alias.
	p := entitlements.Policy{From: time.Now().Add(-100 * 24 * time.Hour), Trial: 30 * 24 * time.Hour, Grace: 7 * 24 * time.Hour}
	recordgate.Set(entitlements.RecordingAllowedSQL(p, "now()", uuid.Nil, recordgate.Alias))
	t.Cleanup(func() { recordgate.Set("") })
	for i := 0; i < 4; i++ {
		passRetire(ctx, t, a)
		passRetire(ctx, t, b)
	}
	if held("rg-p") || held("rg-z") {
		t.Error("a paused account's group is held")
	}
	if !held("rg-q") {
		t.Error("a trial account's group is not held")
	}
	if !held("rg-x") || !held("rg-y") {
		t.Error("a shared truck with one allowed member is not held")
	}
	ids, err := db.ListSubscribableVehicleIDs(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	has := map[string]bool{}
	for _, id := range ids {
		has[id] = true
	}
	if has["rg-veh-p"] || has["rg-veh-z"] || !has["rg-veh-q"] || !has["rg-veh-shared"] {
		t.Errorf("subscribable vehicles = %v: want q and the shared truck, not p or z", ids)
	}
	users, err := db.ListUsersWithRivianSession(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	var pid, qid uuid.UUID
	_ = pool.QueryRowContext(ctx, `SELECT id FROM users WHERE username = 'rg-p'`).Scan(&pid)
	_ = pool.QueryRowContext(ctx, `SELECT id FROM users WHERE username = 'rg-q'`).Scan(&qid)
	sawP, sawQ := false, false
	for _, u := range users {
		sawP = sawP || u == pid
		sawQ = sawQ || u == qid
	}
	if sawP || !sawQ {
		t.Errorf("users with a session: paused seen=%v trial seen=%v", sawP, sawQ)
	}

	// Subscribing resumes: a stripe row for Z, and its group is held again within the next passes.
	if _, err := pool.ExecContext(ctx, `INSERT INTO entitlements (user_id, source, status, current_period_end, external_id) SELECT id, 'stripe', 'active', now() + interval '30 days', 'sub_rg_z' FROM users WHERE username = 'rg-z'`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		passRetire(ctx, t, a)
		passRetire(ctx, t, b)
	}
	if !held("rg-z") {
		t.Error("a subscribed account's group is not held again")
	}
	if held("rg-p") {
		t.Error("an unsubscribed paused account came back")
	}
	// Each held group has exactly one holder (the table's primary key makes two rows impossible; the tokens say which pod).
	seen := map[string]string{}
	for _, s := range []struct {
		name string
		toks []string
	}{{"a", tokensOf(a.GroupTokens())}, {"b", tokensOf(b.GroupTokens())}} {
		for _, g := range s.toks {
			if prev, dup := seen[g]; dup {
				t.Errorf("group %s held by pods %s and %s", g, prev, s.name)
			}
			seen[g] = s.name
		}
	}
}

func tokensOf(toks []leases.GroupToken) []string {
	out := make([]string, len(toks))
	for i, t := range toks {
		out[i] = t.Group
	}
	return out
}

// passRetire is one coordinator tick: lead, then release what was shed or retired (a group that stopped being a candidate: the coordinator stops
// its vehicles first and then calls ReleaseGroup, exactly as for a logout).
func passRetire(ctx context.Context, t *testing.T, s *leases.Store) {
	t.Helper()
	r, err := s.LeadGroups(ctx)
	if err != nil {
		t.Fatalf("%s LeadGroups: %v", s.PodID(), err)
	}
	for _, g := range append(append([]string{}, r.Shed...), r.Retire...) {
		if err := s.ReleaseGroup(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
}
