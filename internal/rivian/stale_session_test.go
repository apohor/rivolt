package rivian

import (
	"testing"

	"github.com/apohor/rivolt/internal/db"
)

// The admin Errors page calls an open drive or charge stuck once the janitor here would have taken it up.
func TestStuckAfterMatchesJanitor(t *testing.T) {
	if db.StuckSessionAfter != StaleSessionAfter {
		t.Fatalf("db.StuckSessionAfter %v, janitor %v", db.StuckSessionAfter, StaleSessionAfter)
	}
}
