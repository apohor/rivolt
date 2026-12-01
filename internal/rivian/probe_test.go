package rivian

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fakeRivian is a gateway that asks for an OTP, lists one vehicle, and streams one frame over a WebSocket that is closed with 1013 after a moment.
func fakeRivian(t *testing.T, csrfCalls *atomic.Int32) (gw, ws string) {
	t.Helper()
	g := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			OperationName string `json:"operationName"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.OperationName {
		case "CreateCSRFToken":
			csrfCalls.Add(1)
			_, _ = io.WriteString(w, `{"data":{"createCsrfToken":{"csrfToken":"c","appSessionToken":"a"}}}`)
		case "Login":
			_, _ = io.WriteString(w, `{"data":{"login":{"__typename":"MobileMFALoginResponse","otpToken":"o"}}}`)
		case "LoginWithOTP":
			_, _ = io.WriteString(w, `{"data":{"loginWithOTP":{"userSessionToken":"u"}}}`)
		case "getUserInfo":
			_, _ = io.WriteString(w, `{"data":{"currentUser":{"id":"user-id-secret","email":"x@example.invalid","vehicles":[{"id":"veh-id-secret","vin":"VIN-SECRET"}]}}}`)
		default:
			w.WriteHeader(400)
		}
	}))
	t.Cleanup(g.Close)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"graphql-transport-ws"}})
		if err != nil {
			return
		}
		ctx := r.Context()
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"connection_ack"}`))
		_, b, err := c.Read(ctx)
		if err != nil {
			return
		}
		var sub struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(b, &sub)
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"next","id":"`+sub.ID+`","payload":{"data":{"vehicleState":{}}}}`))
		time.Sleep(200 * time.Millisecond)
		_ = c.Close(websocket.StatusTryAgainLater, "slow down")
	}))
	t.Cleanup(s.Close)
	return g.URL, "ws" + strings.TrimPrefix(s.URL, "http")
}

func TestProbeRunsTheFlowAndPrintsNoIdentifier(t *testing.T) {
	var csrf atomic.Int32
	gw, ws := fakeRivian(t, &csrf)
	var out bytes.Buffer
	rep, err := RunProbe(context.Background(), "me@example.invalid", "pw-secret", ProbeOptions{
		Stream: time.Second, Endpoint: gw, WSEndpoint: ws,
		ReadOTP: func() (string, error) { return "123456\n", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	rep.Print(&out)
	got := out.String()
	for _, want := range []string{"challenge: otp", "vehicles on the account: 1", "close code 1013: 1 time(s)", "result: ok"} {
		if !strings.Contains(got, want) {
			t.Errorf("report lacks %q:\n%s", want, got)
		}
	}
	if rep.Frames < 1 {
		t.Errorf("frames %d, want at least 1", rep.Frames)
	}
	for _, secret := range []string{"me@example.invalid", "pw-secret", "veh-id-secret", "VIN-SECRET", "user-id-secret", "123456"} {
		if strings.Contains(got, secret) {
			t.Errorf("report leaks %q:\n%s", secret, got)
		}
	}
	if n := csrf.Load(); n != 1 {
		t.Errorf("CreateCSRFToken called %d times, want exactly 1 (no refresh)", n)
	}
}

func TestProbeRefusesAStreamOverTwoMinutes(t *testing.T) {
	_, err := RunProbe(context.Background(), "e", "p", ProbeOptions{Stream: 3 * time.Minute})
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("err %v, want a refusal", err)
	}
	if _, err := RunProbe(context.Background(), "e", "p", ProbeOptions{Stream: MaxProbeOverlap, Endpoint: "http://127.0.0.1:1"}); err != nil && strings.Contains(err.Error(), "refused") {
		t.Fatalf("2 min must be allowed: %v", err)
	}
}

func TestWithoutRefreshKeepsTheSessionAndRefusesTheRemint(t *testing.T) {
	c := NewLive().WithoutRefresh()
	c.csrfToken, c.appSessionToken = "c", "a"
	if err := c.forceRefreshCSRFLocked(context.Background()); !errors.Is(err, ErrRefreshRefused) {
		t.Fatalf("err %v, want ErrRefreshRefused", err)
	}
	if c.csrfToken != "c" || c.appSessionToken != "a" {
		t.Fatal("a refused refresh must not clear the tokens")
	}
}

func TestProductionClientStillRefreshes(t *testing.T) {
	if NewLive().refuseRefresh {
		t.Fatal("NewLive must not refuse refresh")
	}
}

func TestScrubRemovesCredentialsAndTokens(t *testing.T) {
	got := scrub("login me@example.invalid failed with pw-secret and abcdefghijklmnopqrstuvwxyz0123456789", "me@example.invalid", "pw-secret")
	for _, bad := range []string{"me@example.invalid", "pw-secret", "abcdefghijklmnopqrstuvwxyz"} {
		if strings.Contains(got, bad) {
			t.Errorf("scrub kept %q: %s", bad, got)
		}
	}
}
