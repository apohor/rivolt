package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// The admin Vehicles page's "Streaming by pod": how the streamed vehicles are split across the pods now, read from
// the lease tables the pods themselves keep. lease_pods (one row per pod, seen_at renewed every reconcile tick),
// subscription_leases (one row per streamed vehicle: which pod holds it, since when) and account_leases (one row per
// account group). No user, vehicle or account id leaves this file: counts and pod names only.

// PodSeenWithin is how recently a pod must have renewed its lease_pods row to be listed as running. The pods' own
// live window is half the lease TTL (60 s today); twice that keeps a pod that missed one tick on the list.
const PodSeenWithin = 2 * time.Minute

// MovedWithin is the window of the "taken in the last hour" count: a vehicle lease a pod acquired recently (on a
// rollout, a pod restart or a rebalance) rather than one it has held all along.
const MovedWithin = time.Hour

// AdminPod is one pod's share.
type AdminPod struct {
	Pod        string     `json:"pod"`
	Generation string     `json:"generation,omitempty"` // the pod template generation it reported ("" when not in lease_pods)
	StartedAt  *time.Time `json:"started_at,omitempty"`
	SeenAt     *time.Time `json:"seen_at,omitempty"` // last lease_pods renew; nil: it holds leases but is not registered
	Draining   bool       `json:"draining"`
	Vehicles   int        `json:"vehicles"` // vehicle leases it holds now
	Accounts   int        `json:"accounts"` // account group leases it holds now
	MovedIn    int        `json:"moved_in"` // of Vehicles, acquired within MovedWithin
	// Late counts its vehicle leases past half their lifetime since the last renew (the pods renew at a quarter): the
	// pod is falling behind on them, and they will move to another pod if it stays behind.
	Late int `json:"late"`
	// Stale: it has a lease_pods row, but the last renew is older than PodSeenWithin, and it still holds leases (a pod
	// with an old row and no lease is not listed). It stopped registering, or it is gone and its leases have not run
	// out yet.
	Stale bool `json:"stale"`
}

// AdminPods is the whole split.
type AdminPods struct {
	Pods []AdminPod `json:"pods"`
	// Unheld counts vehicle leases that expired within MovedWithin and no pod has taken since: vehicles that lost
	// their pod recently and are not streamed now.
	Unheld int `json:"unheld"`
}

// AdminFleetPods returns the split, busiest pod first, then by name.
func AdminFleetPods(ctx context.Context, d *sql.DB) (AdminPods, error) {
	out := AdminPods{Pods: []AdminPod{}}
	rows, err := d.QueryContext(ctx, `
WITH p AS (SELECT pod_id, generation, started_at, seen_at, draining, seen_at > now() - $1::interval AS fresh FROM lease_pods),
     v AS (SELECT pod_id, count(*) AS n, count(*) FILTER (WHERE acquired_at > now() - $2::interval) AS moved,
                   count(*) FILTER (WHERE now() - renewed_at > (expires_at - renewed_at) / 2) AS late
             FROM subscription_leases WHERE expires_at > now() GROUP BY pod_id),
     g AS (SELECT pod_id, count(*) AS n FROM account_leases WHERE pod_id IS NOT NULL AND expires_at > now() GROUP BY pod_id)
SELECT pod_id, COALESCE(p.generation, ''), p.started_at, p.seen_at, COALESCE(p.draining, false),
       COALESCE(v.n, 0), COALESCE(g.n, 0), COALESCE(v.moved, 0), COALESCE(v.late, 0), p.fresh IS FALSE
  FROM p FULL JOIN v USING (pod_id) FULL JOIN g USING (pod_id)
 WHERE p.fresh OR v.n IS NOT NULL OR g.n IS NOT NULL
 ORDER BY COALESCE(v.n, 0) DESC, pod_id`, pgInterval(PodSeenWithin), pgInterval(MovedWithin))
	if err != nil {
		return out, fmt.Errorf("admin fleet pods: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var p AdminPod
		var started, seen sql.NullTime
		if err := rows.Scan(&p.Pod, &p.Generation, &started, &seen, &p.Draining, &p.Vehicles, &p.Accounts, &p.MovedIn, &p.Late, &p.Stale); err != nil {
			return out, fmt.Errorf("admin fleet pods: %w", err)
		}
		p.StartedAt, p.SeenAt = timePtr(started), timePtr(seen)
		out.Pods = append(out.Pods, p)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("admin fleet pods: %w", err)
	}
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM subscription_leases WHERE expires_at <= now() AND expires_at > now() - $1::interval`,
		pgInterval(MovedWithin)).Scan(&out.Unheld); err != nil {
		return out, fmt.Errorf("admin fleet pods: unheld: %w", err)
	}
	return out, nil
}
