package s3

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestWritesRefusedWithoutTheLease(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { atomic.AddInt32(&hits, 1) }))
	defer srv.Close()
	refuse := errors.New("not held")
	c := &Client{Endpoint: srv.URL, Region: "us-east-1", Bucket: "b", AccessKey: "a", SecretKey: "s", Lease: func(context.Context) error { return refuse }}
	if err := c.Put(context.Background(), "k", []byte("x"), ""); !errors.Is(err, refuse) {
		t.Errorf("put: %v", err)
	}
	if err := c.Delete(context.Background(), "k"); !errors.Is(err, refuse) {
		t.Errorf("delete: %v", err)
	}
	if atomic.LoadInt32(&hits) != 0 {
		t.Errorf("%d requests reached the store", hits)
	}
	c.Lease = nil
	if err := c.Put(context.Background(), "k", []byte("x"), ""); err != nil || atomic.LoadInt32(&hits) != 1 {
		t.Errorf("lease off: err=%v hits=%d", err, hits)
	}
}
