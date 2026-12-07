package rivian

import (
	"testing"

	"github.com/apohor/rivolt/internal/db"
)

// The admin Errors page calls an open drive or charge stuck only once the janitor here has had its chance: a row it
// looks after (an account a pod streams) is at most StaleSessionAfter + one sweep old, including a charge Rivian
// still reports as charging, whose ended_at the janitor moves to now. Two sweeps of margin, so a late sweep is not
// shown as stuck either.
func TestStuckAfterOutlastsJanitor(t *testing.T) {
	if min := StaleSessionAfter + 2*StaleSweepInterval; db.StuckSessionAfter < min {
		t.Fatalf("db.StuckSessionAfter %v, want at least %v (janitor %v + 2 sweeps of %v)", db.StuckSessionAfter, min, StaleSessionAfter, StaleSweepInterval)
	}
}
