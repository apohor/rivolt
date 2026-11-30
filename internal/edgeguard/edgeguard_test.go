package edgeguard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
)

func run(t *testing.T, c Config, h http.Handler, method, remote string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/api/x", strings.NewReader("{}"))
	req.RemoteAddr = remote
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	Middleware(c)(h).ServeHTTP(rec, req)
	return rec
}

var ran bool
var seenAddr, seenCF string
var ok = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	ran = true
	seenAddr, seenCF = r.RemoteAddr, r.Header.Get("CF-Connecting-IP")
	w.WriteHeader(200)
})

func TestLeaseRefusalIsBeforeAnyHandler(t *testing.T) {
	ran = false
	c := Config{Site: "cloud", Held: func() bool { return false }}
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		rec := run(t, c, ok, m, "10.0.0.1:1", nil)
		if rec.Code != 503 || rec.Header().Get(NotExecutedHeader) != "lease" || rec.Header().Get(SiteHeader) != "cloud" || ran {
			t.Fatalf("%s: %d %q ran=%v", m, rec.Code, rec.Header().Get(NotExecutedHeader), ran)
		}
	}
	for _, m := range []string{"GET", "HEAD", "OPTIONS"} {
		if rec := run(t, c, ok, m, "10.0.0.1:1", nil); rec.Code != 200 || rec.Header().Get(NotExecutedHeader) != "" {
			t.Fatalf("%s must not be refused: %d", m, rec.Code)
		}
	}
}

func TestRecoveryRefusalUsesTheSameHeader(t *testing.T) {
	ran = false
	c := Config{Held: func() bool { return true }, InRecovery: func(context.Context) bool { return true }}
	rec := run(t, c, ok, "POST", "10.0.0.1:1", nil)
	if rec.Code != 503 || rec.Header().Get(NotExecutedHeader) != "recovery" || ran {
		t.Fatalf("recovery: %d %q ran=%v", rec.Code, rec.Header().Get(NotExecutedHeader), ran)
	}
	// Not held wins over recovery: one value, "lease".
	c.Held = func() bool { return false }
	if rec := run(t, c, ok, "POST", "10.0.0.1:1", nil); rec.Header().Get(NotExecutedHeader) != "lease" {
		t.Fatal("lease first")
	}
	// A held primary passes.
	c = Config{Held: func() bool { return true }, InRecovery: func(context.Context) bool { return false }}
	if rec := run(t, c, ok, "POST", "10.0.0.1:1", nil); rec.Code != 200 {
		t.Fatal("held primary refused")
	}
}

func TestOffPiecesRefuseNothing(t *testing.T) {
	if rec := run(t, Config{}, ok, "POST", "10.0.0.1:1", nil); rec.Code != 200 || rec.Header().Get(SiteHeader) != "" {
		t.Fatal("zero config must be inert")
	}
}

// Only the middleware emits the signal.
func TestHandlerCannotEmitTheSignal(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"header then write": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(NotExecutedHeader, "lease")
			_, _ = w.Write([]byte("x"))
		},
		"header then status": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(NotExecutedHeader, "lease")
			w.WriteHeader(503)
		},
		"header then flush": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(NotExecutedHeader, "recovery")
			w.(http.Flusher).Flush()
		},
		"lowercase spelling": func(w http.ResponseWriter, r *http.Request) {
			w.Header()["x-rivolt-not-executed"] = []string{"lease"}
			w.WriteHeader(500)
		},
	} {
		rec := run(t, Config{Site: "lab"}, h, "POST", "10.0.0.1:1", nil)
		for k := range rec.Header() {
			if strings.EqualFold(k, NotExecutedHeader) {
				t.Errorf("%s: handler's header reached the client", name)
			}
		}
	}
}

// A handler that sets the header and returns without writing: net/http sends an implicit 200 with it.
func TestHeaderSetWithoutAnyWriteIsStripped(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Header().Set(NotExecutedHeader, "lease") })
	rec := run(t, Config{Site: "lab"}, h, "POST", "10.0.0.1:1", nil)
	if rec.Result().Header.Get(NotExecutedHeader) != "" {
		t.Fatal("implicit 200 leaked the header")
	}
}

func TestProxiedResponseCannotEmitTheSignal(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(NotExecutedHeader, "lease")
		w.WriteHeader(503)
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	proxy := httputil.NewSingleHostReverseProxy(u)
	rec := run(t, Config{Site: "lab"}, proxy, "POST", "10.0.0.1:1", nil)
	if rec.Code != 503 || rec.Header().Get(NotExecutedHeader) != "" {
		t.Fatalf("proxied header leaked: %d %q", rec.Code, rec.Header().Get(NotExecutedHeader))
	}
}

func TestClientCopyOfTheSignalIsRemoved(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(NotExecutedHeader) != "" || r.Header.Get(VisitorHeader) != "" {
			t.Error("client-set internal header reached the handler")
		}
	})
	run(t, Config{}, h, "POST", "10.0.0.1:1", map[string]string{NotExecutedHeader: "lease", VisitorHeader: "198.51.100.1"})
}

// DA condition (b): the visitor address is trusted only with a valid Access JWT for the origin apps.
func TestVisitorAddressNeedsAValidAccessJWT(t *testing.T) {
	verify := func(_ context.Context, jwt string) bool { return jwt == "good" }
	c := Config{Site: "cloud", VerifyOrigin: verify, CFHeaderToo: true}
	hdr := func(jwt string) map[string]string {
		m := map[string]string{VisitorHeader: "192.0.2.7", "CF-Connecting-IP": "203.0.113.1"}
		if jwt != "" {
			m[JWTHeader] = jwt
		}
		return m
	}
	run(t, c, ok, "POST", "10.0.0.1:4000", hdr("good"))
	if seenAddr != "192.0.2.7:4000" || seenCF != "192.0.2.7" {
		t.Fatalf("with a valid JWT: addr %q cf %q", seenAddr, seenCF)
	}
	for name, jwt := range map[string]string{"no JWT": "", "invalid JWT": "forged"} {
		run(t, c, ok, "POST", "10.0.0.1:4000", hdr(jwt))
		if seenAddr != "10.0.0.1:4000" || seenCF != "203.0.113.1" {
			t.Fatalf("%s: header was trusted (addr %q cf %q)", name, seenAddr, seenCF)
		}
	}
	// No verifier configured: never trusted, even with a JWT header.
	run(t, Config{}, ok, "POST", "10.0.0.1:4000", hdr("good"))
	if seenAddr != "10.0.0.1:4000" {
		t.Fatal("trusted with no verifier")
	}
	// Not an address: ignored even with a valid JWT.
	run(t, c, ok, "POST", "10.0.0.1:4000", map[string]string{VisitorHeader: "not-an-ip", JWTHeader: "good"})
	if seenAddr != "10.0.0.1:4000" {
		t.Fatal("trusted a non-address")
	}
}
