// Package edgeguard is the app half of the HA edge Worker (infra cloud/lease/PLAN-STEP8-EDGE.md).
//
// Behind the lease guard flag (RIVOLT_LEASE_GUARD): with the guard off nothing here is wired. It does four things:
//
//   - X-Rivolt-Not-Executed is emitted by THIS middleware only, before any handler runs: "lease" when this site does not hold the lease,
//     "recovery" when its database is a read-only replica. Anything a handler or a proxied (Ory) response sets for that header is removed
//     before it reaches the client, so the edge can trust the header to mean "no handler ran". This covers the app's own handlers and the
//     reverse proxies behind this router (maps). Ory (auth host) is not behind this middleware: the Worker ignores the header there.
//   - X-Rivolt-Site names the site that answered.
//   - X-Rivolt-Visitor-Ip, set by the edge Worker, replaces the visitor address ONLY on a request that carries a valid Access JWT of the
//     Worker's service token for one of the two origin apps. Without one the header is ignored (and removed), so a visitor cannot choose
//     their own address for the per-IP limits.
//   - Refusals apply to writes only (not GET, HEAD, OPTIONS), and only in enforce mode.
package edgeguard

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

const (
	NotExecutedHeader = "X-Rivolt-Not-Executed"
	SiteHeader        = "X-Rivolt-Site"
	VisitorHeader     = "X-Rivolt-Visitor-Ip"
	JWTHeader         = "Cf-Access-Jwt-Assertion"
)

// Config wires the middleware. Zero fields turn the matching piece off.
type Config struct {
	// Site is "lab" or "cloud", stamped on every response.
	Site string
	// Held reports whether this site holds the lease. Non-nil only in enforce mode: it turns on the "lease" refusal of writes.
	Held func() bool
	// InRecovery reports whether the database is a read-only replica. Non-nil only in enforce mode: it turns on the "recovery" refusal.
	InRecovery func(ctx context.Context) bool
	// VerifyOrigin reports whether jwt is a valid Access JWT of the edge Worker's service token for one of the two origin apps.
	// Nil: the visitor header is never trusted.
	VerifyOrigin func(ctx context.Context, jwt string) bool
	// CFHeaderToo also rewrites CF-Connecting-IP to the verified visitor address, for code that reads that header directly (the demo gate).
	CFHeaderToo bool
}

func isSafe(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// Middleware returns the chain element. Mount it after clientip.Middleware.
func Middleware(c Config) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Nothing a client sends may look like our own signal.
			r.Header.Del(NotExecutedHeader)
			visitor := strings.TrimSpace(r.Header.Get(VisitorHeader))
			r.Header.Del(VisitorHeader)
			if c.Site != "" {
				w.Header().Set(SiteHeader, c.Site)
			}
			if visitor != "" && c.VerifyOrigin != nil {
				if ip, err := netip.ParseAddr(visitor); err == nil && c.VerifyOrigin(r.Context(), r.Header.Get(JWTHeader)) {
					s := ip.Unmap().String()
					port := "0"
					if _, p, err := net.SplitHostPort(r.RemoteAddr); err == nil && p != "" {
						port = p
					}
					r.RemoteAddr = net.JoinHostPort(s, port)
					if c.CFHeaderToo {
						r.Header.Set("CF-Connecting-IP", s)
					}
				}
			}
			if !isSafe(r.Method) {
				if c.Held != nil && !c.Held() {
					refuse(w, "lease")
					return
				}
				if c.InRecovery != nil && c.InRecovery(r.Context()) {
					refuse(w, "recovery")
					return
				}
			}
			sw := &stripWriter{ResponseWriter: w}
			next.ServeHTTP(sw, r)
			// A handler that sets the header and returns without writing gets an implicit 200 from net/http: strip before that goes out.
			sw.strip()
		})
	}
}

// refuse is the only place the header is written.
func refuse(w http.ResponseWriter, why string) {
	h := w.Header()
	h.Set(NotExecutedHeader, why)
	h.Set("Content-Type", "application/json")
	h.Set("Retry-After", "30")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "read_only"})
}

// stripWriter removes the signal from whatever a handler or a reverse proxy wrote.
type stripWriter struct {
	http.ResponseWriter
	done bool
}

// delSignal removes the header under any spelling: a handler can write the map directly.
func delSignal(h http.Header) {
	for k := range h {
		if strings.EqualFold(k, NotExecutedHeader) {
			delete(h, k)
		}
	}
}

func (s *stripWriter) strip() {
	if !s.done {
		s.done = true
		delSignal(s.ResponseWriter.Header())
	}
}
func (s *stripWriter) WriteHeader(code int) {
	// 1xx informational responses may be followed by the final header: strip each time.
	delSignal(s.ResponseWriter.Header())
	if code >= 200 {
		s.done = true
	}
	s.ResponseWriter.WriteHeader(code)
}
func (s *stripWriter) Write(b []byte) (int, error) {
	s.strip()
	return s.ResponseWriter.Write(b)
}
func (s *stripWriter) Flush() {
	s.strip()
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach Hijack and the deadlines.
func (s *stripWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }
