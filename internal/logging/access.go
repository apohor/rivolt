package logging

import (
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"
)

// AccessLog emits one structured slog.Info line summarising an HTTP
// request. Split out from HTTPMiddleware so tests (and future
// adapters) can call it directly. Suppresses noisy paths that would
// otherwise dominate Loki: health probes (every readiness tick) and
// the live websocket upgrade (one line per packet would be insane).
//
// uid is the user_id resolved by auth middleware during the request,
// passed in explicitly because middleware-chain context updates don't
// propagate back to this outer scope. uuid.Nil = pre-auth or
// unauthenticated request; we skip the field rather than emit
// "user_id": "00000000-..." which would muddy Loki filters.
//
// authMethod says how the user was authenticated (cookie, kratos, header,
// impersonation, bypass); it is logged only with a user_id.
func AccessLog(r *http.Request, ww middleware.WrapResponseWriter, dur time.Duration, uid uuid.UUID, authMethod string) {
	switch r.URL.Path {
	case "/api/health", "/api/ready":
		return
	}

	attrs := []slog.Attr{
		slog.String("method", r.Method),
		slog.String("path", loggedPath(r.URL.Path)),
		slog.Int("status", ww.Status()),
		slog.Int("bytes", ww.BytesWritten()),
		slog.Duration("dur", dur),
		slog.String("remote", r.RemoteAddr),
	}
	if uid != uuid.Nil {
		attrs = append(attrs, slog.String("user_id", uid.String()))
		if authMethod != "" {
			attrs = append(attrs, slog.String("auth_method", authMethod))
		}
	}
	slog.LogAttrs(r.Context(), slog.LevelInfo, "http", attrs...)
}

// secretPathPrefixes are routes whose last path segment is a credential (a
// signup magic-link token). The segment is dropped from the access log, which is
// kept for 90 days and read by more people than the database.
var secretPathPrefixes = []string{"/api/signup/token/"}

// tilePathPrefixes are routes whose path says where a signed-in user is looking (a map tile address). The access log keeps the route, not the
// tile, so it cannot be read as a location history.
var tilePathPrefixes = []string{"/api/maps/radar/", "/api/maps/forecast-radar/", "/api/maps/dem/", "/api/demo/radar/"}

// RedactedPath is the path as it may be written to a log or a trace: a signup token or a map tile address is replaced by a placeholder.
func RedactedPath(p string) string { return loggedPath(p) }

// loggedPath is the path as it is written to the access log.
func loggedPath(p string) string {
	for _, prefix := range secretPathPrefixes {
		if strings.HasPrefix(p, prefix) {
			return prefix + ":redacted"
		}
	}
	for _, prefix := range tilePathPrefixes {
		if strings.HasPrefix(p, prefix) && !strings.HasSuffix(p, "/frame") && !strings.HasSuffix(p, "/hours") {
			return prefix + ":tile"
		}
	}
	return p
}
