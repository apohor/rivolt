package rivian

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

// The WebSocket paths log Describe(err): the close code and reason stay (ops reads them), server-sent text does not.
func TestDescribeWebSocketErrors(t *testing.T) {
	const secret = "SECRET-SERVER-TEXT"
	closeErr := fmt.Errorf("ws read: %w", websocket.CloseError{Code: websocket.StatusTryAgainLater, Reason: "slow down"})
	got := Describe(closeErr)
	for _, want := range []string{"code=1013", `reason="slow down"`} {
		if !strings.Contains(got, want) {
			t.Errorf("close: %q lacks %q", got, want)
		}
	}
	if got := Describe(websocket.CloseError{Code: 4410, Reason: strings.Repeat("x", 500)}); len(got) > 120 || !strings.Contains(got, "code=4410") {
		t.Errorf("long close reason not bounded: %q", got)
	}

	for name, err := range map[string]error{
		"server error frame": fmt.Errorf("%w: %s", errWSServerError, secret),
		"connection_error":   &wsTextError{kind: "ws connection_error", text: secret},
		"charging gql error": &wsTextError{kind: "ws charging-session subscription error", text: secret},
		"wrapped":            fmt.Errorf("outer: %w", &wsTextError{kind: "ws parallax subscription error", text: secret}),
	} {
		if got := Describe(err); strings.Contains(got, secret) || !strings.Contains(got, "ws") {
			t.Errorf("%s: Describe = %q", name, got)
		}
		if !strings.Contains(err.Error(), secret) {
			t.Errorf("%s: Error() should keep the text for the event ring", name)
		}
	}
	// An arbitrary error still describes as its Go type only.
	if got := Describe(errors.New(secret)); strings.Contains(got, secret) {
		t.Errorf("plain error leaked: %q", got)
	}
}
