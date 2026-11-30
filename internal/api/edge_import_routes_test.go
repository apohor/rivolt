package api

import (
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/db"
	"github.com/go-chi/chi/v5"
)

// The edge Worker treats imports and bulk uploads specially (never buffered, never held: they run for minutes and cannot be replayed). Its list of
// path prefixes is testdata/edge-import-prefixes.txt, copied into the private infra repo next to the Worker. This test fails when a route that looks like
// an import, upload, restore or bulk write is not covered by the list, or a listed prefix covers no route: update the file, then the infra copy.

var importLike = regexp.MustCompile(`(?i)import|upload|restore|bulk`)

// Routes that match importLike but are small, replayable writes (or not served through the edge at all). Each needs a reason.
var notImports = map[string]string{
	"/api/settings/home-location/restore": "one small JSON write, replayable",
	"/api/admin/archive/restore":          "admin host only, never through the edge Worker",
}

func covers(prefix, path string) bool { return path == prefix || strings.HasPrefix(path, prefix+"/") }

func TestEdgeImportPrefixesMatchTheRouter(t *testing.T) {
	raw, err := os.ReadFile("testdata/edge-import-prefixes.txt")
	if err != nil {
		t.Fatal(err)
	}
	var prefixes []string
	for _, l := range strings.Split(string(raw), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			prefixes = append(prefixes, l)
		}
	}
	svc, err := auth.New(auth.Config{UserIDFor: db.UserIDFor})
	if err != nil {
		t.Fatal(err)
	}
	h := New(Deps{Auth: svc, HistoryImport: true}) // HistoryImport mounts /api/import/* and /api/imports
	var all, writes []string
	if err := chi.Walk(h.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		all = append(all, route)
		if method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions {
			writes = append(writes, route)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, route := range writes {
		if !importLike.MatchString(route) {
			continue
		}
		if _, ok := notImports[route]; ok {
			continue
		}
		hit := false
		for _, p := range prefixes {
			hit = hit || covers(p, route)
		}
		if !hit {
			t.Errorf("write route %s looks like an import but no prefix in testdata/edge-import-prefixes.txt covers it", route)
		}
	}
	for _, p := range prefixes {
		hit := false
		for _, route := range all {
			hit = hit || covers(p, route)
		}
		if !hit {
			t.Errorf("prefix %s covers no route: remove it (or the route moved)", p)
		}
	}
	for route := range notImports {
		found := false
		for _, r := range all {
			found = found || r == route
		}
		if !found {
			t.Errorf("notImports entry %s is not a route any more", route)
		}
	}
}
