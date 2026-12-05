// Package signupsource is where a new account came from, recorded once when
// the account is created (users.signup_client and users.signup_source,
// migration 0130) so the owner can see which signups come from the iPhone app
// and which from the web, and roughly how people found Rivolt.
//
// Both values are small closed vocabularies, never a URL, a referrer, a
// query string or an IP: the client is read from the User-Agent's device
// class (or the app sign-in flow), the source is a bucket the web app works
// out from the landing page's utm_source or referrer host and keeps in the
// first-party rivolt_src cookie (web/src/lib/signupSource.ts). Anything not
// in the vocabulary is "unknown". A request carrying Do Not Track or Global
// Privacy Control records "unknown" for both (internal/db).
package signupsource

import (
	"context"
	"net/http"
	"strings"
)

// Clients: the iPhone app's sign-in sheet, or a browser on a phone/tablet or
// a computer.
const (
	ClientIOSApp     = "ios_app"
	ClientWebMobile  = "web_mobile"
	ClientWebDesktop = "web_desktop"
	Unknown          = "unknown"
)

// Clients is the whole client vocabulary (the metric's label values).
var Clients = []string{ClientIOSApp, ClientWebMobile, ClientWebDesktop, Unknown}

// Sources is the whole acquisition vocabulary. Keep it in step with
// web/src/lib/signupSource.ts (vocab_test.go checks).
var Sources = []string{
	"app_store", "google", "search", "ai", "reddit", "rivian_forums", "discord",
	"social", "github", "direct", "other", Unknown,
}

// CookieName is the first-party cookie the web app sets with the source bucket.
const CookieName = "rivolt_src"

// AppFinishPath is where the iPhone app's sign-in returns after the web
// sign-in (internal/api appauth). An OIDC flow that returns here started in
// the app.
const AppFinishPath = "/api/auth/app/finish"

// Info is one signup's client and source.
type Info struct {
	Client string
	Source string
}

func valid(v string, list []string) bool {
	for _, x := range list {
		if v == x {
			return true
		}
	}
	return false
}

// ValidSource reports whether s is in the source vocabulary.
func ValidSource(s string) bool { return valid(s, Sources) }

// Normalize maps anything outside the vocabularies to Unknown.
func (i Info) Normalize() Info {
	if !valid(i.Client, Clients) {
		i.Client = Unknown
	}
	if !valid(i.Source, Sources) {
		i.Source = Unknown
	}
	return i
}

// ClientFromUserAgent is the device class of a browser User-Agent: a phone or
// tablet is web_mobile, anything else non-empty web_desktop. iPadOS Safari
// reports a Mac User-Agent and so counts as desktop.
func ClientFromUserAgent(ua string) string {
	ua = strings.TrimSpace(ua)
	if ua == "" {
		return Unknown
	}
	for _, m := range []string{"iPhone", "iPad", "iPod", "Android", "Mobile"} {
		if strings.Contains(ua, m) {
			return ClientWebMobile
		}
	}
	return ClientWebDesktop
}

// SourceFromCookie is the rivolt_src cookie's bucket, or "" when the request
// has none or it isn't in the vocabulary.
func SourceFromCookie(r *http.Request) string {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return ""
	}
	if v := strings.TrimSpace(c.Value); ValidSource(v) {
		return v
	}
	return ""
}

// Resolve is a signup's Info from the browser's User-Agent, the source bucket
// ("" if none) and whether the sign-in started in the iPhone app. An app
// signup with no web source came through the App Store install.
func Resolve(userAgent, source string, appFlow bool) Info {
	i := Info{Client: ClientFromUserAgent(userAgent), Source: source}
	if appFlow {
		i.Client = ClientIOSApp
		if i.Source == "" || i.Source == "direct" {
			i.Source = "app_store"
		}
	}
	if i.Source == "" {
		i.Source = Unknown
	}
	return i.Normalize()
}

// FromRequest is Resolve for a request that creates the account itself (the
// token sign-up POST): its User-Agent and rivolt_src cookie.
func FromRequest(r *http.Request) Info {
	return Resolve(r.UserAgent(), SourceFromCookie(r), false)
}

type ctxKey struct{}

// With tags ctx with a signup's Info; the account insert reads it.
func With(ctx context.Context, i Info) context.Context {
	return context.WithValue(ctx, ctxKey{}, i.Normalize())
}

// From is the Info With put in ctx, and whether there was one. An account
// created without one (an admin creating a user, a test) is unknown/unknown
// and is not counted as a signup.
func From(ctx context.Context) (Info, bool) {
	i, ok := ctx.Value(ctxKey{}).(Info)
	if !ok {
		return Info{Client: Unknown, Source: Unknown}, false
	}
	return i, true
}
