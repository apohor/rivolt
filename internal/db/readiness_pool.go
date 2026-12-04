package db

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// ReadinessPoolMaxConns is the readiness pool's size: one connection per pod, counted in the chart's connection budget
// (dbConnections, _shared/db-connection-budget.md) on top of the system and request pools.
const ReadinessPoolMaxConns = 1

// OpenReadinessPool opens the dedicated pool GET /api/ready asks "is this database the writable primary?" on (switchover design R1,
// DA MUST 2). It is never handed to request handling or background work, so a saturated request or system pool cannot fail readiness
// on every pod at once and turn an overload into a full outage. It connects lazily (no dial here: a pod whose database is down still
// starts), holds at most one open and one idle connection, and recycles its connection after a few minutes. The caller bounds every
// use with its own timeout, connect included.
func OpenReadinessPool(dsn string) (*sql.DB, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, fmt.Errorf("DATABASE_URL is empty")
	}
	d, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open pgx: %w", err)
	}
	d.SetMaxOpenConns(ReadinessPoolMaxConns)
	d.SetMaxIdleConns(ReadinessPoolMaxConns)
	d.SetConnMaxLifetime(5 * time.Minute)
	return d, nil
}
