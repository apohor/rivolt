package push

import (
	"context"
	"errors"
	"net/http"
	"testing"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/apohor/rivolt/internal/leaseguard"
)

type countSender struct{ n int }

func (c *countSender) SendNotification([]byte, *webpush.Subscription, *webpush.Options) (*http.Response, error) {
	c.n++
	return nil, errors.New("must not be reached in this test")
}

func TestWebPushRefusedWithoutTheLease(t *testing.T) {
	cs := &countSender{}
	svc := NewService(nil, VAPID{}, nil)
	svc.sender = cs
	svc.WithLease(func(context.Context) error { return leaseguard.ErrNotHeld })
	err := svc.sendOne(context.Background(), nil, Subscription{Endpoint: "https://web.push.apple.com/x"}, Payload{Title: "t"})
	if !errors.Is(err, leaseguard.ErrNotHeld) || cs.n != 0 {
		t.Fatalf("err=%v sends=%d: a refused web push must reach no push service and return ErrNotHeld unchanged", err, cs.n)
	}
}
