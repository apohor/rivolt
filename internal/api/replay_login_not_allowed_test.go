package api

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/metrics"
	"github.com/apohor/rivolt/internal/rivian"
)

func replayLoginNotAllowed(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	uid := uuid.New()
	feed := rivian.NewSampleReplayFeed(nil, time.Hour, nil)
	feed.SetAllowedUsers(func(u uuid.UUID) bool { return u != uid })
	reg := rivian.NewReplayAccountRegistry(feed, nil)
	h := handleRivianLogin(reg, nil, nil, nil, nil, metrics.New(), nil)
	r := httptest.NewRequest(http.MethodPost, "/api/settings/rivian/login", bytes.NewBufferString(`{"email":"a@example.invalid","password":"x"}`))
	r = r.WithContext(auth.WithUser(r.Context(), uid))
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

// A replay sign-in refused by the install's allowlist is a 403 with its own text, never the 502 a Rivian outage gets.
func TestReplaySignInNotOnTheAllowlistIs403(t *testing.T) {
	w := replayLoginNotAllowed(t)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d (%s), want 403", w.Code, w.Body.String())
	}
}

// Only the replay refusal changed: the status mapping for everything else is as before, so a live client's answers are untouched.
func TestHTTPStatusForUpstreamKeepsItsOtherMappings(t *testing.T) {
	if got := httpStatusForUpstream(fmt.Errorf("wrapped: %w", rivian.ErrReplayNotAllowed)); got != http.StatusForbidden {
		t.Errorf("wrapped ErrReplayNotAllowed = %d, want 403", got)
	}
	if got := httpStatusForUpstream(errors.New("network down")); got != http.StatusBadGateway {
		t.Errorf("a plain error = %d, want 502", got)
	}
	if got := httpStatusForUpstream(rivian.ErrNeedsReauth); got != http.StatusUnauthorized {
		t.Errorf("ErrNeedsReauth = %d, want 401", got)
	}
	if got := httpStatusForUpstream(rivian.ErrUpstreamPaused); got != http.StatusServiceUnavailable {
		t.Errorf("ErrUpstreamPaused = %d, want 503", got)
	}
}
