package push

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestAPNsRefusedWithoutTheLease(t *testing.T) {
	key, pemKey := testKey(t)
	var hits int32
	a := apnsServer(t, key, pemKey, func(w http.ResponseWriter, r *http.Request) { atomic.AddInt32(&hits, 1) })
	refuse := errors.New("not held")
	a.WithLease(func(context.Context) error { return refuse })
	tok := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	err := a.Send(context.Background(), EnvProduction, tok, "n1")
	var ae *APNsError
	if !errors.Is(err, refuse) || errors.As(err, &ae) || atomic.LoadInt32(&hits) != 0 {
		t.Fatalf("err=%v hits=%d: a refusal must reach no one and must not look like an Apple answer (it would prune the token)", err, hits)
	}
	a.WithLease(nil)
	if err := a.Send(context.Background(), EnvProduction, tok, "n1"); err != nil || atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("lease removed: err=%v hits=%d", err, hits)
	}
}
