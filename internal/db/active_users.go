package db

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"
)

// ActiveUserWindows and ActiveUserClients are rivolt_active_users' label values.
var (
	ActiveUserWindows = []string{"1d", "7d", "30d"}
	ActiveUserClients = []string{"app", "web", "any"}
)

// ActiveUsers maps [window, client] to the number of accounts with a session seen in that window: client "app" is the iPhone app's
// bearer sessions (sessions.kind 'app'), "web" the browser's, "any" either. Session rows are the only record of use; a session purged 30
// days after it ends takes its last_seen_at with it, so 30d is a floor. The demo account is left out.
type ActiveUsers map[[2]string]int

const activeUsersSQL = `
SELECT
  count(DISTINCT user_id) FILTER (WHERE last_seen_at > now() - interval '1 day'   AND kind = 'app'),
  count(DISTINCT user_id) FILTER (WHERE last_seen_at > now() - interval '1 day'   AND kind <> 'app'),
  count(DISTINCT user_id) FILTER (WHERE last_seen_at > now() - interval '1 day'),
  count(DISTINCT user_id) FILTER (WHERE last_seen_at > now() - interval '7 days'  AND kind = 'app'),
  count(DISTINCT user_id) FILTER (WHERE last_seen_at > now() - interval '7 days'  AND kind <> 'app'),
  count(DISTINCT user_id) FILTER (WHERE last_seen_at > now() - interval '7 days'),
  count(DISTINCT user_id) FILTER (WHERE last_seen_at > now() - interval '30 days' AND kind = 'app'),
  count(DISTINCT user_id) FILTER (WHERE last_seen_at > now() - interval '30 days' AND kind <> 'app'),
  count(DISTINCT user_id) FILTER (WHERE last_seen_at > now() - interval '30 days')
FROM sessions
WHERE last_seen_at > now() - interval '30 days' AND user_id <> $1`

// ReadActiveUsers counts active accounts (see ActiveUsers). d must be the system pool: sessions are read across users.
func ReadActiveUsers(ctx context.Context, d *sql.DB, demo uuid.UUID) (ActiveUsers, error) {
	var n [9]int
	if err := d.QueryRowContext(ctx, activeUsersSQL, demo).Scan(&n[0], &n[1], &n[2], &n[3], &n[4], &n[5], &n[6], &n[7], &n[8]); err != nil {
		return nil, err
	}
	out := ActiveUsers{}
	i := 0
	for _, w := range ActiveUserWindows {
		for _, c := range ActiveUserClients {
			out[[2]string{w, c}] = n[i]
			i++
		}
	}
	return out, nil
}

// RunActiveUsers reports ReadActiveUsers now and then every interval until ctx ends. A failed read reports nothing, so the gauges keep
// their last values.
func RunActiveUsers(ctx context.Context, d *sql.DB, demo uuid.UUID, every time.Duration, report func(ActiveUsers)) {
	if d == nil || report == nil {
		return
	}
	read := func() {
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if a, err := ReadActiveUsers(rctx, d, demo); err == nil {
			report(a)
		}
	}
	read()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			read()
		}
	}
}
