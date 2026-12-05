package signupsource

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func quoted(s string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`["']([a-z_]+)["']`).FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	sort.Strings(out)
	return out
}

func sorted(l []string) []string {
	c := append([]string(nil), l...)
	sort.Strings(c)
	return c
}

// The source vocabulary lives in two places: this package and the web app that sets the cookie. A bucket the web app sets but the
// server doesn't know is silently stored as unknown.
func TestVocabulariesAgree(t *testing.T) {
	web, err := os.ReadFile("../../web/src/lib/signupSource.ts")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)SIGNUP_SOURCES = \[(.*?)\] as const`).FindSubmatch(web)
	if m == nil {
		t.Fatal("SIGNUP_SOURCES not found in web/src/lib/signupSource.ts")
	}
	want := sorted(append(quoted(string(m[1])), Unknown))
	if got := sorted(Sources); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("Sources %v, web SIGNUP_SOURCES (+unknown) %v", got, want)
	}
}
