package signupsource

import (
	"context"
	"net/http/httptest"
	"testing"
)

const (
	uaIPhone  = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1"
	uaAndroid = "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Mobile Safari/537.36"
	uaMac     = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15"
)

func TestClientFromUserAgent(t *testing.T) {
	for ua, want := range map[string]string{
		uaIPhone:  ClientWebMobile,
		uaAndroid: ClientWebMobile,
		uaMac:     ClientWebDesktop,
		"":        Unknown,
		"   ":     Unknown,
	} {
		if got := ClientFromUserAgent(ua); got != want {
			t.Errorf("ClientFromUserAgent(%q) = %q, want %q", ua, got, want)
		}
	}
}

func TestResolve(t *testing.T) {
	cases := []struct {
		name    string
		ua, src string
		app     bool
		want    Info
	}{
		{"mobile web from reddit", uaIPhone, "reddit", false, Info{ClientWebMobile, "reddit"}},
		{"desktop, no cookie", uaMac, "", false, Info{ClientWebDesktop, Unknown}},
		{"app, no web source", uaIPhone, "", true, Info{ClientIOSApp, "app_store"}},
		{"app, direct", uaIPhone, "direct", true, Info{ClientIOSApp, "app_store"}},
		{"app, landed from discord first", uaIPhone, "discord", true, Info{ClientIOSApp, "discord"}},
		{"bad source", uaMac, "https://evil.example/?q=1", false, Info{ClientWebDesktop, Unknown}},
	}
	for _, c := range cases {
		if got := Resolve(c.ua, c.src, c.app); got != c.want {
			t.Errorf("%s: Resolve = %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestSourceFromCookieRejectsUnknownValues(t *testing.T) {
	for v, want := range map[string]string{
		"google":                  "google",
		"rivian_forums":           "rivian_forums",
		"www.reddit.com":          "",
		"google,reddit":           "",
		"203.0.113.9":             "",
		"https://rivolt.dev/?x=y": "",
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Cookie", CookieName+"="+v)
		if got := SourceFromCookie(r); got != want {
			t.Errorf("cookie %q: got %q, want %q", v, got, want)
		}
	}
	if got := SourceFromCookie(httptest.NewRequest("GET", "/", nil)); got != "" {
		t.Errorf("no cookie: got %q", got)
	}
}

func TestContext(t *testing.T) {
	if i, ok := From(context.Background()); ok || i != (Info{Unknown, Unknown}) {
		t.Fatalf("untagged ctx: %+v %v", i, ok)
	}
	ctx := With(context.Background(), Info{Client: "tablet", Source: "google"})
	i, ok := From(ctx)
	if !ok || i != (Info{Unknown, "google"}) {
		t.Fatalf("tagged ctx normalizes: %+v %v", i, ok)
	}
}
