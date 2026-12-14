package recordgate

import "testing"

func TestNoGateChangesNothing(t *testing.T) {
	Set("")
	if Expr() != "" || And() != "" || Join("v.user_id") != "" {
		t.Fatalf("unset: %q %q %q", Expr(), And(), Join("v.user_id"))
	}
	Set("TRUE")
	if Expr() != "" || And() != "" || Join("v.user_id") != "" {
		t.Fatal("TRUE is no gate")
	}
}

func TestGateIsAppendedAndJoined(t *testing.T) {
	Set("ru.x")
	t.Cleanup(func() { Set("") })
	if got := And(); got != " AND (ru.x)" {
		t.Errorf("And = %q", got)
	}
	if got := Join("s.user_id"); got != " JOIN users ru ON ru.id = s.user_id" {
		t.Errorf("Join = %q", got)
	}
}
