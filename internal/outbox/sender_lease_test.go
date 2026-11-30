package outbox

import (
	"context"
	"testing"
)

// While the site does not hold the lease a tick claims nothing: with no store behind the sender, any claim would panic.
func TestSenderClaimsNothingWithoutTheLease(t *testing.T) {
	s := NewSender(nil, nil)
	s.Register(KindEmail, func(context.Context, Row) error { return nil })
	s.Held = func() bool { return false }
	n, err := s.Once(context.Background())
	if n != 0 || err != nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
}
