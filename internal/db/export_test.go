package db

import (
	"context"
	"database/sql"
	"time"
)

// Hooks for the external integration tests (migrate_job_integration_test.go).

const MigrationLockIDForTest = migrationLockID

func SetMigrationTimingsForTest(lockWait, lockPoll, schemaPollEvery time.Duration) (restore func()) {
	w, p, s := migrationLockWait, migrationLockPoll, schemaPoll
	migrationLockWait, migrationLockPoll, schemaPoll = lockWait, lockPoll, schemaPollEvery
	return func() { migrationLockWait, migrationLockPoll, schemaPoll = w, p, s }
}

// RunMigrationForTest applies one migration the way Migrate does (transactional, or the no-transaction form).
func RunMigrationForTest(ctx context.Context, d *sql.DB, id, body string) error {
	return run(ctx, d, migration{id: id, sql: body})
}

// MigrationFile is one embedded migration, for the probe (migrate_probe_integration_test.go).
type MigrationFile struct{ ID, SQL string }

// MigrationFilesForTest lists the embedded migrations in apply order.
func MigrationFilesForTest() ([]MigrationFile, error) {
	steps, err := loadMigrations()
	if err != nil {
		return nil, err
	}
	out := make([]MigrationFile, len(steps))
	for i, m := range steps {
		out[i] = MigrationFile{ID: m.id, SQL: m.sql}
	}
	return out, nil
}

// RunMigrationRetryForTest is RunMigrationForTest with the bounded lock retry Migrate uses.
func RunMigrationRetryForTest(ctx context.Context, d *sql.DB, id, body string) error {
	return runWithLockRetry(ctx, d, migration{id: id, sql: body})
}

func SetLockRetryForTest(budget, min, max time.Duration) (restore func()) {
	b, lo, hi := lockRetryBudget, lockRetryMin, lockRetryMax
	lockRetryBudget, lockRetryMin, lockRetryMax = budget, min, max
	return func() { lockRetryBudget, lockRetryMin, lockRetryMax = b, lo, hi }
}

// RunnerSettingsForTest is the runner's SET LOCAL limits, and AppliesRunnerLimitsForTest says which files get them, for the probe.
const RunnerSettingsForTest = runnerSettings

func AppliesRunnerLimitsForTest(id string) bool { return appliesRunnerLimits(id) }

func LockRetryBudgetForTest() time.Duration { return lockRetryBudget }

// AdminVehiclesQueryForTest is the admin Vehicles page query, for its EXPLAIN check.
func AdminVehiclesQueryForTest(after string, limit int) (string, []any, error) {
	return adminVehiclesQuery(AdminVehiclesAll, after, limit)
}

// ActivityQueryForTest is the admin Live feed query, for its EXPLAIN check.
func ActivityQueryForTest() string { return activityQuery() }

// AdminVehiclesFilterQueryForTest is the Vehicles page query under a filter, for its EXPLAIN check.
func AdminVehiclesFilterQueryForTest(f AdminVehicleFilter, limit int) (string, []any, error) {
	return adminVehiclesQuery(f, "", limit)
}

// StuckSessionsQueriesForTest are the Errors page's stuck-session count and account list, the strings
// AdminFleetErrors runs, for their EXPLAIN check.
func StuckSessionsQueriesForTest() (count, users string) { return stuckCountQuery, stuckUsersQuery }

// FleetNowQueryForTest is the Vehicles header counts' query, for its EXPLAIN check.
func FleetNowQueryForTest() string { return fleetNowQuery }
