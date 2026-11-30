package stripebill

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestStripeClientRefusedWithoutTheLease(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	refuse := errors.New("not held")
	c := &Client{BaseURL: srv.URL, SecretKey: "sk_test_x", Lease: func(context.Context) error { return refuse }}
	// reads are gated too: nothing reaches Stripe from a site without the lease
	if err := c.do(context.Background(), http.MethodGet, "/v1/prices", nil, "", nil); !errors.Is(err, refuse) || atomic.LoadInt32(&hits) != 0 {
		t.Fatalf("err=%v hits=%d", err, hits)
	}
	c.Lease = nil
	if err := c.do(context.Background(), http.MethodGet, "/v1/prices", nil, "", nil); err != nil || atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("lease off: err=%v hits=%d", err, hits)
	}
}

// A webhook delivery at a site without the lease is answered 503 before anything is stored, so Stripe's retry is applied for real later.
func TestWebhookRefusedWithoutTheLeaseStoresNothing(t *testing.T) {
	body := []byte(`{"id":"evt_1","type":"customer.subscription.updated","created":1,"data":{"object":{}}}`)
	h := &Handler{Secret: "whsec_test", Lease: func(context.Context) error { return errors.New("not held") }} // DB nil: any apply would panic
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/stripe/webhook", nil)
	req.Body = http.NoBody
	req = httptest.NewRequest(http.MethodPost, "/stripe/webhook", bytesReader(body))
	req.Header.Set("Stripe-Signature", Sign(body, "whsec_test", h.now()))
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("code %d, want 503", rr.Code)
	}
}

func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }
