package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// One source for "open now": the exporter function's WHERE equals the snapshot's.
func TestOpenChargesCountFnSameWhereAsSnapshot(t *testing.T) {
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") } // whitespace only: the LIKE pattern must match byte for byte, \_ included
	where := regexp.MustCompile(`(?s)WHERE (final_state LIKE '[^']*' AND ended_at > now\(\) - interval '10 minutes')`)
	app, err := os.ReadFile("open_charges.go")
	if err != nil {
		t.Fatal(err)
	}
	mig, err := os.ReadFile(filepath.Join("..", "..", "internal", "db", "migrations", "0129_open_charges_count_fn.sql"))
	if err != nil {
		t.Fatal(err)
	}
	a, m := where.FindSubmatch(app), where.FindSubmatch(mig)
	if a == nil || m == nil || norm(string(a[1])) != norm(string(m[1])) {
		t.Fatalf("open-now WHERE differs: app %q, migration %q", a, m)
	}
}
