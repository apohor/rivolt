// Package oidc adds an OIDC sign-in path alongside the static
// operator credential in internal/auth.
//
// # Why a separate package
//
// Auth's job is "given a request, produce a user_id and plant a
// session cookie". That contract is upheld by Login (static creds)
// and Middleware (header). Adding a third issuer in the same
// package would couple every code path to the OIDC dependency
// chain (go-oidc, go-jose, golang.org/x/oauth2). Keeping OIDC out
// here means a self-host build that doesn't enable OIDC pays zero
// runtime cost and zero binary-size cost beyond the imports
// themselves.
//
// # The flow
//
//	GET  /api/auth/oidc/{provider}/start
//	     → 302 to provider.AuthURL(state) with a state+nonce cookie
//
//	GET  /api/auth/oidc/{provider}/callback?code&state
//	     → verify state cookie matches query param
//	     → exchange code for tokens
//	     → verify ID token signature + nonce + audience
//	     → resolve identity → stable UUID via auth's UserIDFor
//	     → upsert users row → mint Rivolt session cookie
//	     → 302 back into the SPA (configurable post-login URL)
//
// # Identity resolution
//
// We use the verified email claim as the auth username when
// present (Google + most enterprise IdPs always emit it for sign-
// in scopes). Falling back to `iss + ":" + sub` keeps the
// deterministic-UUID contract working even for IdPs that withhold
// email. The same UUIDv5 namespace is shared with cookie / header
// auth, so a user who signs in once by password and once by OIDC
// (same email) lands on the same tenant key — no data fork.
//
// # Security checklist (RFC 6749 §10 + OpenID Connect Core §3.1.2)
//
//   - state: random 32 bytes, set in an HttpOnly+Secure cookie,
//     compared with constant time at callback. CSRF-class
//     defense.
//   - nonce: same 32-byte token reused as the OIDC nonce; verified
//     by go-oidc against the ID token claim.
//   - PKCE: S256, verifier stored in the same state cookie alongside
//     the state value. Defends against authcode interception on
//     hostile networks.
//   - Cookie scope: the state cookie is per-callback only,
//     SameSite=Lax (Strict would block the cross-site redirect
//     itself), Path=/api/auth/oidc, MaxAge=10m.
//
// # Multi-provider
//
// One Service hosts a registry of providers keyed by short name
// (e.g. "google", "authentik"). The router mounts every provider
// under /api/auth/oidc/{name}/{start|callback}; a provider that
// fails to bootstrap (DNS, bad issuer URL) is logged and skipped
// rather than crashing the whole server.
package oidc

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/apohor/rivolt/internal/identity"
	"github.com/apohor/rivolt/internal/logging"
	"github.com/apohor/rivolt/internal/signupsource"
)

// ProviderConfig is one IdP's static configuration, supplied by
// the operator via env. All fields are required except Scopes
// (which defaults to {"openid","email","profile"}).
type ProviderConfig struct {
	// Name is the short URL slug — e.g. "google". Lowercased and
	// alphanum-only is recommended; we don't enforce it because
	// the operator owns their own URL space.
	Name string

	// Kind selects the wire protocol. "" or "oidc" is the default:
	// standard OIDC discovery + ID-token verification. "oauth2-github"
	// is GitHub's non-OIDC OAuth2 — no ID token, identity comes from
	// the REST /user + /user/emails endpoints. New kinds go behind a
	// single switch in buildProvider/handleCallback so the shared
	// PKCE, state cookie, and cap-guard plumbing keeps applying.
	Kind string

	// DisplayName is what the SPA puts on the button. "Google",
	// "Authentik", "GitHub". Falls back to Name if empty.
	DisplayName string

	// IssuerURL is the OIDC discovery root (without
	// /.well-known/openid-configuration; go-oidc appends it).
	// Examples: "https://accounts.google.com",
	// "https://auth.example.com". Ignored when Kind="oauth2-github".
	IssuerURL string

	// UsernameKey lets this provider's bare preferred_username (no
	// "@") be an account key when two or more providers are
	// configured (RIVOLT_OIDC_<NAME>_USERNAME_KEY=true). With a single
	// provider it is always allowed, as it has always been.
	UsernameKey bool

	// ClientID / ClientSecret are the OAuth2 application
	// credentials. ClientSecret may be empty for public clients
	// (PKCE-only), though most server-side flows ship one.
	ClientID     string
	ClientSecret string

	// RedirectURL is the absolute URL of /api/auth/oidc/{name}/
	// callback as the IdP will redirect the browser there. We
	// build it once at config time so a misconfigured base URL
	// fails fast.
	RedirectURL string

	// Scopes overrides the default scope set. Most IdPs are happy
	// with the default; some (Authentik) need an extra scope to
	// emit groups.
	Scopes []string

	// AppleTeamID, AppleKeyID and ApplePrivateKey (the .p8 PEM) sign
	// the client secret for Kind="apple" (see apple.go). ClientID is
	// the Services ID; ClientSecret is unused.
	AppleTeamID     string
	AppleKeyID      string
	ApplePrivateKey string
}

// ErrUserForbidden is the sentinel main returns from EnsureUser
// when the resolved user row exists but has been admin-disabled.
// The callback handler maps it to a 403 with a user-facing
// message; any other error becomes a generic 500.
var ErrUserForbidden = errors.New("oidc: user forbidden")

// ErrCapExceeded is the sentinel CapGuard returns when the signup
// cap would be exceeded by creating a new user. The callback maps
// it to a redirect to CapOverflowURL with the email pre-filled.
var ErrCapExceeded = errors.New("oidc: signup cap exceeded")

// ErrSignupDisabled is the sentinel CapGuard returns when
// RIVOLT_SIGNUP_DISABLED is on and the identity has no account (and
// isn't the bootstrap admin or the first user of an empty install).
// The callback redirects to the login page with a clear message.
var ErrSignupDisabled = errors.New("oidc: signups disabled")

// Service is the OIDC handler set, registered under
// /api/auth/oidc by api.go. Multiple providers live in one
// Service.
type Service struct {
	// authIssuer hands out cookies for an authenticated user_id.
	// Implemented by *auth.Service.IssueSession. Kept as a func
	// dependency rather than an import to avoid a cycle and to
	// make the handler trivially testable.
	issueSession func(w http.ResponseWriter, r *http.Request, uid uuid.UUID) error

	// providerCount is how many providers are configured (counting
	// ones still retrying discovery).
	providerCount int

	// userExists, see Config.UserExists.
	userExists func(ctx context.Context, username string) (bool, error)

	// ensureUser upserts the user row for (username, email,
	// displayName) and returns the stable UUID. Wired to
	// db.EnsureUserFull by main.
	ensureUser func(ctx context.Context, username, email, displayName string, emailVerified bool) (uuid.UUID, error)

	// capGuard, when non-nil, runs before ensureUser. It should
	// return ErrCapExceeded if creating a new account would
	// exceed the configured signup cap. Returning nil for an
	// already-existing username is how sign-ins stay exempt.
	capGuard func(ctx context.Context, username, email string, emailVerified bool) error

	// capOverflowURL is where the callback redirects when capGuard
	// returns ErrCapExceeded. Default "/signup/full".
	capOverflowURL string

	// errorURL is where the callback redirects on any sign-in
	// failure (expired state, IdP error, verification failure,
	// disabled account, infra error) instead of rendering a raw
	// http.Error page. The SPA route reads ?error + ?error_description
	// and shows a friendly banner with a retry. Default "/login".
	errorURL string

	// userIDFor is shared with auth.Service. Currently unused by
	// OIDC (we always go through ensureUser, which calls
	// UserIDFor itself), but kept on the struct in case a future
	// path wants to resolve UUIDs without writing a DB row.
	userIDFor func(string) uuid.UUID

	// postLoginURL is where the callback redirects after a
	// successful sign-in. Defaults to "/" so the SPA's normal
	// boot flow takes over.
	postLoginURL string

	// secureCookie marks the state cookie Secure; should match
	// auth.Service's setting.
	secureCookie bool

	// log is the structured logger; defaults to slog.Default().
	log *slog.Logger

	// mu guards providers. Most reads happen on the hot path
	// (every /api/auth/oidc/* request), so the RWMutex pays for
	// itself even though writes are rare (only at bootstrap and
	// background retry).
	mu sync.RWMutex

	// providers indexed by Name. Initially populated by New;
	// subsequently mutated by the retry goroutine when an IdP
	// that was unreachable at startup becomes available.
	providers map[string]*provider

	// appleLinks, see Config.AppleLinks.
	appleLinks AppleLinks

	// linkIntents, sessionLive and linkObserve, see Config.
	linkIntents AppleLinkIntents
	sessionLive func(ctx context.Context, uid uuid.UUID, sessionHash []byte) (bool, error)
	linkObserve func(outcome string)
}

type provider struct {
	cfg      ProviderConfig
	verifier *oidc.IDTokenVerifier
	oauth    *oauth2.Config
	apple    *appleConfig // Kind="apple" only
}

// Config bundles the wiring main hands to New. Splitting it from
// ProviderConfig keeps the per-IdP knobs separate from the
// service-wide identity / cookie wiring.
type Config struct {
	IssueSession func(w http.ResponseWriter, r *http.Request, uid uuid.UUID) error
	EnsureUser   func(ctx context.Context, username, email, displayName string, emailVerified bool) (uuid.UUID, error)
	// UserExists reports whether an account is keyed by username. Used
	// to refuse a sign-in that would take over (or orphan) an account
	// keyed by an email the IdP did not verify. nil fails closed.
	UserExists   func(ctx context.Context, username string) (bool, error)
	UserIDFor    func(string) uuid.UUID
	PostLoginURL string
	SecureCookie bool
	Logger       *slog.Logger
	Providers    []ProviderConfig

	// CapGuard, when non-nil, gates new-account creation in the
	// OIDC callback. Wired to a flags.Store + db.UserExists check
	// in main. nil disables the cap (every sign-in proceeds).
	CapGuard func(ctx context.Context, username, email string, emailVerified bool) error

	// CapOverflowURL is the SPA path the callback redirects to
	// when CapGuard returns ErrCapExceeded. Defaults to
	// "/signup/full".
	CapOverflowURL string

	// ErrorURL is the SPA path the callback redirects to on any
	// sign-in failure. Defaults to "/login", which renders the
	// error banner inline above the provider buttons.
	ErrorURL string

	// AppleLinks finds and records Apple identities' accounts. An
	// "apple" provider refuses every sign-in without it.
	AppleLinks AppleLinks

	// AppleLinkIntents and SessionLive turn on "Link Apple to my account"
	// (BeginAppleLink and the callback's link mode). Without them, linking
	// is not available and every Apple callback is a sign-in.
	AppleLinkIntents AppleLinkIntents
	SessionLive      func(ctx context.Context, uid uuid.UUID, sessionHash []byte) (bool, error)
	// LinkObserve, when set, is told each link outcome (the metric's vocabulary).
	LinkObserve func(outcome string)
}

// New builds a Service. Providers that fail to bootstrap (DNS
// failure, transient discovery error, invalid issuer URL) are
// logged at WARN and retried in the background with exponential
// backoff — the rest still come up. That's the right posture for
// a self-hosted deploy where Rivolt and its IdP (e.g. Hydra) might race at
// boot: the provider becomes available without an operator restart
// once discovery succeeds.
func New(ctx context.Context, cfg Config) (*Service, error) {
	if cfg.IssueSession == nil {
		return nil, errors.New("oidc.New: IssueSession is required")
	}
	if cfg.EnsureUser == nil {
		return nil, errors.New("oidc.New: EnsureUser is required")
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	post := strings.TrimSpace(cfg.PostLoginURL)
	overflow := strings.TrimSpace(cfg.CapOverflowURL)
	if overflow == "" {
		overflow = "/signup/full"
	}
	if post == "" {
		post = "/"
	}
	errURL := strings.TrimSpace(cfg.ErrorURL)
	if errURL == "" {
		errURL = "/login"
	}
	s := &Service{
		issueSession:   cfg.IssueSession,
		ensureUser:     cfg.EnsureUser,
		userExists:     cfg.UserExists,
		providerCount:  len(cfg.Providers),
		capGuard:       cfg.CapGuard,
		capOverflowURL: overflow,
		errorURL:       errURL,
		userIDFor:      cfg.UserIDFor,
		postLoginURL:   post,
		secureCookie:   cfg.SecureCookie,
		log:            log,
		providers:      make(map[string]*provider),
		appleLinks:     cfg.AppleLinks,
		linkIntents:    cfg.AppleLinkIntents,
		sessionLive:    cfg.SessionLive,
		linkObserve:    cfg.LinkObserve,
	}
	var pending []ProviderConfig
	for _, pc := range cfg.Providers {
		p, err := buildProvider(ctx, pc)
		if err != nil {
			log.Warn("oidc: provider bootstrap failed; will retry in background",
				"provider", pc.Name, "issuer", pc.IssuerURL, "err", err)
			pending = append(pending, pc)
			continue
		}
		s.providers[pc.Name] = p
		log.Info("oidc: provider ready", "provider", pc.Name, "issuer", pc.IssuerURL)
	}
	if len(pending) > 0 {
		go s.retryPending(ctx, pending)
	}
	return s, nil
}

// retryPending re-attempts discovery for providers that failed at
// startup. Backoff doubles from 5s up to a 5m cap; ctx
// cancellation stops the loop. Once a provider succeeds it's
// dropped from the pending list and added to the live map under
// the write lock.
func (s *Service) retryPending(ctx context.Context, pending []ProviderConfig) {
	const (
		minDelay = 5 * time.Second
		maxDelay = 5 * time.Minute
	)
	delay := minDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		var still []ProviderConfig
		for _, pc := range pending {
			p, err := buildProvider(ctx, pc)
			if err != nil {
				s.log.Debug("oidc: provider retry failed",
					"provider", pc.Name, "issuer", pc.IssuerURL, "err", err)
				still = append(still, pc)
				continue
			}
			s.mu.Lock()
			s.providers[pc.Name] = p
			s.mu.Unlock()
			s.log.Info("oidc: provider ready (after retry)",
				"provider", pc.Name, "issuer", pc.IssuerURL)
		}
		if len(still) == 0 {
			return
		}
		pending = still
		if delay < maxDelay {
			delay *= 2
			if delay > maxDelay {
				delay = maxDelay
			}
		}
	}
}

func buildProvider(ctx context.Context, pc ProviderConfig) (*provider, error) {
	if pc.Name == "" {
		return nil, errors.New("name required")
	}
	if pc.ClientID == "" {
		return nil, errors.New("client ID required")
	}
	if pc.RedirectURL == "" {
		return nil, errors.New("redirect URL required")
	}
	if pc.Kind == "oauth2-github" {
		return buildGitHubProvider(pc), nil
	}
	if pc.IssuerURL == "" {
		return nil, errors.New("issuer URL required")
	}
	op, err := oidc.NewProvider(ctx, pc.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("discovery: %w", err)
	}
	scopes := pc.Scopes
	if len(scopes) == 0 {
		scopes = []string{oidc.ScopeOpenID, "email", "profile"}
	}
	var apple *appleConfig
	if pc.Kind == kindApple {
		key, err := parseAppleKey(pc.ApplePrivateKey)
		if err != nil {
			return nil, fmt.Errorf("apple private key: %w", err)
		}
		apple = &appleConfig{teamID: pc.AppleTeamID, keyID: pc.AppleKeyID, key: key,
			revokeURL: strings.TrimRight(pc.IssuerURL, "/") + "/auth/revoke"}
		var disc struct {
			RevocationEndpoint string `json:"revocation_endpoint"`
		}
		if op.Claims(&disc) == nil && disc.RevocationEndpoint != "" {
			apple.revokeURL = disc.RevocationEndpoint
		}
		if len(pc.Scopes) == 0 {
			scopes = []string{"name", "email"}
		}
	}
	return &provider{
		cfg:   pc,
		apple: apple,
		verifier: op.Verifier(&oidc.Config{
			ClientID: pc.ClientID,
		}),
		oauth: &oauth2.Config{
			ClientID:     pc.ClientID,
			ClientSecret: pc.ClientSecret,
			RedirectURL:  pc.RedirectURL,
			// Force client_secret_post. Without this, Go's oauth2
			// library auto-detects (defaults to client_secret_basic
			// on the first attempt). Hydra (and most providers
			// configured with token_endpoint_auth_method=
			// client_secret_post) reject the mismatched method
			// outright instead of letting the
			// library fall back, so we pin the style here.
			Endpoint: func() oauth2.Endpoint {
				ep := op.Endpoint()
				ep.AuthStyle = oauth2.AuthStyleInParams
				return ep
			}(),
			Scopes: scopes,
		},
	}, nil
}

// buildGitHubProvider builds a provider entry for GitHub's
// OAuth2-only flow. GitHub doesn't issue ID tokens; identity is
// resolved by calling the REST API after token exchange. The
// returned provider has verifier=nil; handleCallback branches on
// cfg.Kind to skip ID-token verification.
//
// Default scopes: "read:user" + "user:email". The first lets us
// pull the GitHub login; the second is required to read a
// verified primary email for accounts that hide email publicly.
func buildGitHubProvider(pc ProviderConfig) *provider {
	scopes := pc.Scopes
	if len(scopes) == 0 {
		scopes = []string{"read:user", "user:email"}
	}
	return &provider{
		cfg:      pc,
		verifier: nil,
		oauth: &oauth2.Config{
			ClientID:     pc.ClientID,
			ClientSecret: pc.ClientSecret,
			RedirectURL:  pc.RedirectURL,
			Endpoint: oauth2.Endpoint{
				AuthURL:   "https://github.com/login/oauth/authorize",
				TokenURL:  "https://github.com/login/oauth/access_token",
				AuthStyle: oauth2.AuthStyleInParams,
			},
			Scopes: scopes,
		},
	}
}

// Mount installs the OIDC routes onto r under /oidc:
//
//	GET /oidc/{provider}/start
//	GET /oidc/{provider}/callback
//
// Caller is api.go, which mounts this whole group under /api/auth.
func (s *Service) Mount(r chi.Router) {
	r.Route("/oidc", func(r chi.Router) {
		r.Get("/", s.handleProviders)
		r.Get("/{provider}/start", s.handleStart)
		r.Get("/{provider}/callback", s.handleCallback)
		// Apple's form_post callback (apple.go); other providers 405.
		r.Post("/{provider}/callback", s.handleCallback)
	})
}

// Providers returns the registered providers in a JSON-friendly
// shape — used by the SPA to decide whether to render any social-
// login buttons. Returning the start URL pre-built keeps the
// frontend free of routing knowledge.
func (s *Service) Providers() []ProviderListing {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ProviderListing, 0, len(s.providers))
	for _, p := range s.providers {
		display := p.cfg.DisplayName
		if display == "" {
			display = p.cfg.Name
		}
		out = append(out, ProviderListing{
			Name:        p.cfg.Name,
			DisplayName: display,
			StartURL:    "/api/auth/oidc/" + p.cfg.Name + "/start",
		})
	}
	sortProviderListings(out)
	return out
}

// providerRank is the order the sign-in buttons show in: Email, Apple, Google, GitHub, then any other by name (Apple's button must be at least as prominent as the others, App Store 4.8). The registry is a map, so
// without this the order changed from one request to the next (qa saw /onboarding and /login disagree). The Email button is the
// "hydra" provider (registry name "hydra", display name "Email"), so it is recognised by either name or its display name.
func providerRank(p ProviderListing) int {
	name, display := strings.ToLower(p.Name), strings.ToLower(p.DisplayName)
	switch {
	case name == "hydra" || name == "email" || display == "email":
		return 0
	case name == "apple" || display == "apple":
		return 1
	case name == "google" || display == "google":
		return 2
	case name == "github" || display == "github":
		return 3
	}
	return 4
}

func sortProviderListings(l []ProviderListing) {
	sort.Slice(l, func(i, j int) bool {
		ri, rj := providerRank(l[i]), providerRank(l[j])
		if ri != rj {
			return ri < rj
		}
		return l[i].Name < l[j].Name
	})
}

// ProviderListing is the public shape of a registered IdP.
type ProviderListing struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	StartURL    string `json:"start_url"`
}

func (s *Service) handleProviders(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.Providers())
}

// stateCookieName scopes the per-flow state to the OIDC subtree.
// One cookie per concurrent login attempt; a second attempt on
// the same browser overwrites the first, which is fine because we
// don't want the user juggling two pending flows anyway.
const stateCookieName = "rivolt_oidc_state"

// stateMaxAge is the user's window to complete the IdP roundtrip.
// Ten minutes is plenty for an interactive login (Google can take
// ~15s when the user has to consent to scopes for the first
// time); much longer just expands the replay window.
const stateMaxAge = 10 * time.Minute

// flowState is the body of the state cookie. We store it base64-
// JSON rather than as separate cookies to keep the bookkeeping
// (CSRF token, PKCE verifier, return URL) atomic — the browser
// either presents a complete state or none.
type flowState struct {
	Provider string `json:"p"`
	State    string `json:"s"` // CSRF/state token
	Nonce    string `json:"n"` // OIDC nonce
	Verifier string `json:"v"` // PKCE code_verifier
	Return   string `json:"r"` // post-login redirect target
	// Link marks a "Link Apple to my account" flow. A hint only (the cookie is unsigned): it can only make the callback stricter,
	// refusing a flow whose request has expired instead of letting it end as an ordinary sign-in.
	Link bool `json:"l,omitempty"`
	// Src is the signup source bucket from the first-party rivolt_src cookie at start (signupsource.Sources), read here because
	// Apple's form_post callback is a cross-site POST that carries no SameSite=Lax cookie. Like Return, a hint the browser could
	// change: it only labels a new account's users.signup_source, and anything outside the vocabulary is stored as unknown.
	Src string `json:"src,omitempty"`
}

func (s *Service) handleStart(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "provider")
	s.mu.RLock()
	p, ok := s.providers[name]
	s.mu.RUnlock()
	if !ok {
		http.Error(w, "unknown provider", http.StatusNotFound)
		return
	}
	ret := strings.TrimSpace(r.URL.Query().Get("return"))
	// Only honour same-site paths to avoid open-redirect via
	// ?return=https://evil.example (see safeReturnPath).
	if !safeReturnPath(ret) {
		ret = s.postLoginURL
	}
	_, cookieVal, authURL, err := s.startFlow(p, name, ret, false, signupsource.SourceFromCookie(r))
	if err != nil {
		http.Error(w, "start", http.StatusInternalServerError)
		return
	}
	s.setStateCookie(w, p, cookieVal)
	http.Redirect(w, r, authURL, http.StatusFound)
}

// startFlow makes the state, nonce and PKCE verifier for one sign-in with p and returns the flow state, the state cookie's
// value and the provider's authorize URL.
func (s *Service) startFlow(p *provider, name, ret string, link bool, src string) (flowState, string, string, error) {
	// state == nonce: we generate one 32-byte random and use it
	// for both. Reusing is safe because the nonce is opaque to
	// us — only the IdP echoes it back inside the signed ID
	// token, and only we compare the state cookie. They can't
	// collide because they live in different protocols.
	stateRaw, err := randURL(32)
	if err != nil {
		return flowState{}, "", "", err
	}
	verifier, err := randURL(48) // 64 chars after base64 — within RFC 7636 43-128 range.
	if err != nil {
		return flowState{}, "", "", err
	}
	st := flowState{
		Provider: name,
		State:    stateRaw,
		Nonce:    stateRaw,
		Verifier: verifier,
		Return:   ret,
		Link:     link,
		Src:      src,
	}
	cookieVal, err := encodeState(st)
	if err != nil {
		return flowState{}, "", "", err
	}
	opts := []oauth2.AuthCodeOption{
		oidc.Nonce(stateRaw),
		oauth2.SetAuthURLParam("code_challenge", pkceChallenge(verifier)),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	}
	if p.cfg.Kind == kindApple {
		// Required by Apple when asking for name or email.
		opts = append(opts, oauth2.SetAuthURLParam("response_mode", "form_post"))
	}
	return st, cookieVal, p.oauth.AuthCodeURL(stateRaw, opts...), nil
}

func (s *Service) handleCallback(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "provider")
	s.mu.RLock()
	p, ok := s.providers[name]
	s.mu.RUnlock()
	if !ok {
		http.Error(w, "unknown provider", http.StatusNotFound)
		return
	}
	isApple := p.cfg.Kind == kindApple
	// link is set when this callback finishes a "Link Apple to my account" request (see consumeLinkIntent); every failure then
	// goes back to Settings, not to the sign-in page.
	var link *AppleLinkIntent
	linkFlow := false // link != nil, or the cookie says this flow began as a link
	fail := func(code, description string) {
		if link != nil || linkFlow {
			s.failLink(w, r, code)
			return
		}
		s.failRedirect(w, r, code, description)
	}
	// Apple answers with a form POST; every other provider with a GET.
	if isApple != (r.Method == http.MethodPost) {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	if isApple {
		// Single use: whatever happens next, the Apple state is spent.
		clearAppleCookie(w, name)
		r.Body = http.MaxBytesReader(w, r.Body, appleFormMax)
		if err := r.ParseForm(); err != nil {
			fail("session_expired", "Your sign-in session expired. Please try again.")
			return
		}
		q = r.PostForm
		// Before any check that can fail: the request is spent whatever happens next.
		var err error
		if link, err = s.consumeLinkIntent(r.Context(), q.Get("state")); err != nil {
			s.log.Error("oidc: apple link request", "err", logging.ScrubErr(err))
			fail("server_error", "Something went wrong on our end. Please try again.")
			return
		}
	}
	c, err := stateCookieFor(r, p)
	if err != nil {
		fail("session_expired", "Your sign-in session expired. Please try again.")
		return
	}
	st, err := decodeState(c.Value)
	if err != nil {
		fail("session_expired", "Your sign-in session expired. Please try again.")
		return
	}
	// Defence in depth: provider mismatch means the user
	// completed a different flow than the cookie claims. Refuse.
	if st.Provider != name {
		fail("session_expired", "Your sign-in session expired. Please try again.")
		return
	}
	if isApple && st.Link {
		linkFlow = true
		if link == nil { // began as a link, but the request is gone or spent: never an ordinary sign-in
			fail("session_expired", "Your sign-in session expired. Please try again.")
			return
		}
	}
	if errParam := q.Get("error"); errParam != "" {
		s.log.Warn("oidc: idp returned error",
			"provider", name,
			"error", errParam,
			"description", logging.ScrubEmails(q.Get("error_description")))
		// Surface the IdP's own description when it sent one (e.g.
		// "access_denied" when the user clicks Cancel), else a generic
		// line keyed off the error code.
		desc := strings.TrimSpace(q.Get("error_description"))
		if desc == "" {
			desc = "The identity provider reported an error (" + errParam + ")."
		}
		fail("idp_error", desc)
		return
	}
	gotState := q.Get("state")
	if subtle.ConstantTimeCompare([]byte(gotState), []byte(st.State)) != 1 {
		fail("session_expired", "Your sign-in session expired. Please try again.")
		return
	}
	code := q.Get("code")
	if code == "" {
		fail("session_expired", "Your sign-in session expired. Please try again.")
		return
	}

	secret, err := exchangeSecretFor(p, time.Now())
	if err != nil {
		s.log.Error("oidc: client secret", "provider", name, "err", err)
		fail("server_error", "Something went wrong on our end. Please try again.")
		return
	}
	oc := *p.oauth
	oc.ClientSecret = secret
	tok, err := oc.Exchange(r.Context(), code,
		oauth2.SetAuthURLParam("code_verifier", st.Verifier),
	)
	if err != nil {
		s.log.Warn("oidc: token exchange failed", "provider", name, "err", logging.ScrubErr(err))
		fail("provider_error", "Couldn't complete sign-in with the provider. Please try again.")
		return
	}
	var (
		claimSub, claimEmail, claimPreferred, claimName string
		claimEmailVerified, claimPrivateEmail           bool
	)
	if p.cfg.Kind == "oauth2-github" {
		gh, err := fetchGitHubIdentity(r.Context(), tok.AccessToken)
		if err != nil {
			s.log.Warn("oidc: github identity fetch failed", "provider", name, "err", logging.ScrubErr(err))
			fail("provider_error", "Couldn't complete sign-in with the provider. Please try again.")
			return
		}
		// GitHub doesn't emit a stable namespaced sub; we use its
		// numeric user ID prefixed so resolveIdentity's iss+sub
		// fallback yields "github:42" rather than a bare integer.
		claimSub = "github:" + gh.IDStr
		claimEmail = gh.Email
		claimEmailVerified = gh.EmailVerified
		claimPreferred = gh.Login
		claimName = gh.Name
	} else {
		rawIDToken, ok := tok.Extra("id_token").(string)
		if !ok || rawIDToken == "" {
			fail("provider_error", "Couldn't complete sign-in with the provider. Please try again.")
			return
		}
		idTok, err := p.verifier.Verify(r.Context(), rawIDToken)
		if err != nil {
			s.log.Warn("oidc: id_token verify failed", "provider", name, "err", logging.ScrubErr(err))
			fail("verification_failed", "We couldn't verify your sign-in. Please try again.")
			return
		}
		if subtle.ConstantTimeCompare([]byte(idTok.Nonce), []byte(st.Nonce)) != 1 {
			fail("verification_failed", "We couldn't verify your sign-in. Please try again.")
			return
		}
		var claims struct {
			Sub               string   `json:"sub"`
			Email             string   `json:"email"`
			EmailVerified     flexBool `json:"email_verified"`
			IsPrivateEmail    flexBool `json:"is_private_email"` // Apple's relay address
			PreferredUsername string   `json:"preferred_username"`
			Name              string   `json:"name"`
		}
		if err := idTok.Claims(&claims); err != nil {
			fail("verification_failed", "We couldn't verify your sign-in. Please try again.")
			return
		}
		claimSub = claims.Sub
		claimEmail = claims.Email
		claimEmailVerified = bool(claims.EmailVerified)
		claimPrivateEmail = bool(claims.IsPrivateEmail)
		claimPreferred = claims.PreferredUsername
		claimName = claims.Name
	}
	if link != nil {
		s.finishAppleLink(w, r, *link, claimSub, tok.RefreshToken)
		return
	}
	if isApple {
		// Apple's id_token carries no name; the form's unsigned "user"
		// field does, on the first authorization only (prefill only).
		claimName = appleFirstName(q.Get("user"))
		claimPreferred = ""
	}
	key := resolveIdentityKey(p.cfg.IssuerURL, claimSub, claimEmail, claimEmailVerified, claimPreferred, identity.TrustUnverifiedOIDCEmail(),
		s.bareUsernameKeyOK(p.cfg))
	username, email := key.Username, key.Email
	newAccount := true // for Apple: whether the account doesn't exist yet
	if isApple {
		acct, ok := s.appleAccount(w, r, claimSub, claimPrivateEmail, key)
		if !ok {
			return
		}
		username, email, newAccount = acct.username, acct.email, acct.isNew
		if acct.linked {
			// The linked account keeps its own address; nothing
			// about Apple's email is a key or a candidate now.
			claimEmailVerified = false
			key.UnverifiedCandidates = nil
		}
	}
	if len(key.UnverifiedCandidates) > 0 {
		// The old rules would have keyed on one of these unverified
		// values. If an account already lives under any of them,
		// signing in would be a takeover and a fresh iss:sub account
		// would orphan its owner: refuse. With none, the iss:sub key
		// above stands (a new, isolated identity). Fails closed when
		// existence can't be checked.
		for _, cand := range key.UnverifiedCandidates {
			exists := true
			if s.userExists != nil {
				var uerr error
				exists, uerr = s.userExists(r.Context(), cand)
				if uerr != nil {
					s.log.Error("oidc: account lookup", "err", logging.ScrubErr(uerr))
					fail("server_error", "Something went wrong on our end. Please try again.")
					return
				}
			}
			if exists {
				s.log.Info("oidc: sign-in refused", "provider", name, "reason", "email_unverified: account exists under an unverified identifier")
				s.clearStateCookie(w)
				fail("email_unverified", "Your identity provider hasn't verified your email address. Verify it there and try again, or ask your administrator.")
				return
			}
		}
	}
	if username == "" {
		// Without a stable identity we can't safely mint a
		// session — refusing is correct.
		fail("verification_failed", "Your provider didn't share enough information to sign you in.")
		return
	}
	display := strings.TrimSpace(claimName)
	if display == "" {
		display = strings.TrimSpace(claimPreferred)
	}
	if isApple && !newAccount {
		display = "" // the name only prefills a new account
	}

	if s.capGuard != nil {
		if err := s.capGuard(r.Context(), username, email, claimEmailVerified && email != ""); err != nil {
			if errors.Is(err, ErrSignupDisabled) {
				s.log.Info("oidc: sign-in refused", "provider", name, "reason", "signups_disabled: unknown identity")
				s.clearStateCookie(w)
				fail("signups_disabled", "Sign-ups are closed on this server. Ask the administrator for an account.")
				return
			}
			if errors.Is(err, ErrCapExceeded) {
				s.log.Info("oidc: signup cap exceeded, redirecting",
					"provider", name, "email_hash", logging.IDHash(email))
				s.clearStateCookie(w)
				sep := "?"
				if strings.Contains(s.capOverflowURL, "?") {
					sep = "&"
				}
				target := s.capOverflowURL + sep
				if !isApple { // never put an Apple (possibly relay) address in a URL
					target += "email=" + url.QueryEscape(email) + "&"
				}
				http.Redirect(w, r, target+"provider="+url.QueryEscape(name), http.StatusFound)
				return
			}
			s.log.Error("oidc: cap guard failed", "err", logging.ScrubErr(err))
			fail("server_error", "Something went wrong on our end. Please try again.")
			return
		}
	}

	// A new account records where it came from (internal/signupsource): the browser's device class, or the iPhone app when this
	// sign-in returns to the app's finish page, and the source bucket kept at start.
	signupCtx := signupsource.With(r.Context(), signupsource.Resolve(r.UserAgent(), st.Src, st.Return == signupsource.AppFinishPath))
	uid, err := s.ensureUser(signupCtx, username, email, display, claimEmailVerified && email != "")
	if err != nil {
		// ErrUserForbidden lets main signal "this row exists but
		// has been admin-disabled" without leaking the column
		// name into the error string. Anything else is treated
		// as a transient infrastructure failure.
		if errors.Is(err, ErrUserForbidden) {
			s.log.Warn("oidc: sign-in refused", "user_hash", logging.IDHash(username))
			fail("account_disabled", "This account has been disabled. Contact the administrator if you think this is a mistake.")
			return
		}
		s.log.Error("oidc: ensure user", "err", logging.ScrubErr(err))
		fail("server_error", "Something went wrong on our end. Please try again.")
		return
	}
	if isApple {
		// Before the session: an account already linked to another
		// Apple ID doesn't get signed in by this one.
		if err := s.appleLinks.Link(r.Context(), uid, claimSub, tok.RefreshToken); err != nil {
			if errors.Is(err, ErrAppleLinkConflict) {
				s.log.Info("oidc: sign-in refused", "provider", name, "reason", "apple_linked: account linked to another Apple ID")
				fail("apple_linked", "This account is already connected to a different Apple ID. Sign in with that Apple ID or the method you used before.")
				return
			}
			s.log.Error("oidc: apple link", "err", logging.ScrubErr(err))
			fail("server_error", "Something went wrong on our end. Please try again.")
			return
		}
	}
	if err := s.issueSession(w, r, uid); err != nil {
		s.log.Error("oidc: issue session", "err", logging.ScrubErr(err))
		fail("server_error", "Something went wrong on our end. Please try again.")
		return
	}
	s.clearStateCookie(w)

	// Checked again here, not only at the start: the redirect is what a
	// browser follows, so it is validated where it is issued.
	ret := st.Return
	if !safeReturnPath(ret) {
		ret = s.postLoginURL
	}
	http.Redirect(w, r, ret, http.StatusFound)
}

// safeReturnPath reports whether p is a same-site path that is safe to put in
// a Location header after sign-in: it starts with a single "/", parses with no
// scheme, host or userinfo, and holds no backslash or control character.
// Browsers treat "\" as "/" in a URL, so "/\evil.example" would otherwise be
// the protocol-relative "//evil.example"; a tab or newline is dropped by the
// URL parser, so "/\t/evil.example" would be too.
func safeReturnPath(p string) bool {
	if p == "" || p[0] != '/' || strings.HasPrefix(p, "//") {
		return false
	}
	for _, c := range p {
		if c == '\\' || c < 0x20 || c == 0x7f {
			return false
		}
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" {
		return false
	}
	return strings.HasPrefix(u.Path, "/") && !strings.HasPrefix(u.Path, "//")
}

// failRedirect aborts a sign-in by clearing the state cookie and
// sending the browser to errorURL with a stable machine code and a
// human-readable description. The SPA maps the code to friendly copy
// (falling back to the description) and offers a retry. Using a 302
// instead of http.Error means the user lands back in the app shell
// rather than on a bare white error page.
func (s *Service) failRedirect(w http.ResponseWriter, r *http.Request, code, description string) {
	s.clearStateCookie(w)
	sep := "?"
	if strings.Contains(s.errorURL, "?") {
		sep = "&"
	}
	http.Redirect(w, r,
		s.errorURL+sep+"error="+url.QueryEscape(code)+"&error_description="+url.QueryEscape(description),
		http.StatusFound)
}

func (s *Service) clearStateCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     stateCookieName,
		Value:    "",
		Path:     "/api/auth/oidc",
		HttpOnly: true,
		Secure:   s.secureCookie,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// identityKey is resolveIdentityKey's answer.
type identityKey struct {
	// Username is the account key ("" when nothing stable exists).
	Username string
	// Email is the normalised email the IdP gave (display info; may be
	// unverified).
	Email string
	// UnverifiedCandidates are the values (an unverified email, an
	// email-shaped or non-key bare preferred_username) that the old
	// rules would have used as the key. Username is then the iss:sub
	// key, and the caller must refuse the sign-in if an account already
	// exists under any candidate: that is the takeover path, and a
	// fresh iss:sub account would silently orphan its owner.
	UnverifiedCandidates []string
}

// resolveIdentityKey picks the deterministic account key for an IdP
// principal.
//
//  1. A verified email wins: it joins cleanly across auth methods.
//  2. A bare preferred_username (no "@") keys an account only for an
//     IdP that sent NO email at all (that is what it is for: IdPs
//     without the email scope), and only when bareUsernameOK: with
//     several providers configured two IdPs could mint the same bare
//     name, so each must opt in (RIVOLT_OIDC_<NAME>_USERNAME_KEY).
//     When an email is present it is never keyed on: a username (the
//     email local part from first-party Hydra, a free-text display
//     name, a GitHub login) is not unique across people or IdPs.
//  3. Anything else the old rules would have keyed on (an unverified
//     email, an email-shaped preferred_username, a non-key bare
//     name) is a candidate. It is a key only with trustUnverified
//     (RIVOLT_OIDC_TRUST_UNVERIFIED_EMAIL), which restores the old
//     order: preferred_username, then email; bare names still need
//     bareUsernameOK. Otherwise the key is iss:sub and the candidates
//     are returned for the caller's refuse-if-exists check.
//  4. iss:sub is the floor, unique per IdP, unreachable from any other
//     sign-in path.
func resolveIdentityKey(iss, sub, email string, emailVerified bool, preferred string, trustUnverified, bareUsernameOK bool) identityKey {
	email = strings.ToLower(strings.TrimSpace(email))
	preferred = strings.ToLower(strings.TrimSpace(preferred))
	if email != "" && emailVerified {
		return identityKey{Username: email, Email: email}
	}
	bare := preferred != "" && !strings.Contains(preferred, "@")
	if email == "" && bare && bareUsernameOK {
		return identityKey{Username: preferred}
	}
	if trustUnverified {
		switch {
		case bare && bareUsernameOK:
			return identityKey{Username: preferred, Email: email}
		case preferred != "" && !bare:
			return identityKey{Username: preferred, Email: email}
		case email != "":
			return identityKey{Username: email, Email: email}
		}
	}
	var cands []string
	for _, c := range []string{preferred, email} {
		if c != "" {
			cands = append(cands, c)
		}
	}
	synthetic := ""
	if strings.TrimSpace(sub) != "" {
		// Lowercased so case-insensitive UUIDv5 stays stable.
		synthetic = strings.ToLower(strings.TrimSpace(iss) + ":" + strings.TrimSpace(sub))
	}
	return identityKey{Username: synthetic, Email: email, UnverifiedCandidates: cands}
}

// bareUsernameKeyOK reports whether a bare preferred_username may key
// an account for provider pc: always with a single provider (today's
// behaviour), otherwise only for providers that opted in.
func (s *Service) bareUsernameKeyOK(pc ProviderConfig) bool {
	return s.providerCount <= 1 || pc.UsernameKey
}

// githubIdentity is the normalised shape we extract from GitHub's
// REST API. IDStr is the stringified numeric user id (GitHub's
// stable identifier); Email is the verified primary when one
// exists, otherwise empty.
type githubIdentity struct {
	IDStr         string
	Login         string
	Name          string
	Email         string
	EmailVerified bool
}

// fetchGitHubIdentity calls /user and /user/emails with the OAuth2
// access token and merges the result. We prefer the primary verified
// email from /user/emails over the (possibly null or unverified)
// email on /user — public-email-off accounts always populate the
// former when the user:email scope is granted.
func fetchGitHubIdentity(ctx context.Context, accessToken string) (githubIdentity, error) {
	type ghUser struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	type ghEmail struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	client := &http.Client{Timeout: 10 * time.Second}
	get := func(url string, out any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+accessToken)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "rivolt-oidc")
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("github %s: %s", url, resp.Status)
		}
		return json.NewDecoder(resp.Body).Decode(out)
	}
	var u ghUser
	if err := get("https://api.github.com/user", &u); err != nil {
		return githubIdentity{}, fmt.Errorf("user: %w", err)
	}
	id := githubIdentity{
		IDStr: fmt.Sprintf("%d", u.ID),
		Login: u.Login,
		Name:  u.Name,
		Email: u.Email,
	}
	var emails []ghEmail
	if err := get("https://api.github.com/user/emails", &emails); err != nil {
		// Non-fatal: fall back to whatever /user gave us. The
		// caller's resolveIdentity will use the login if email
		// stays empty.
		return id, nil
	}
	for _, e := range emails {
		if e.Primary && e.Verified {
			id.Email = e.Email
			id.EmailVerified = true
			return id, nil
		}
	}
	return id, nil
}

// randURL returns n random bytes encoded URL-safe base64. Stable
// length: 4 * ceil(n/3) − padding.
func randURL(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// pkceChallenge derives the S256 code_challenge from a verifier.
// RFC 7636 §4.2: BASE64URL(SHA256(verifier)).
func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func encodeState(st flowState) (string, error) {
	b, err := json.Marshal(st)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func decodeState(raw string) (flowState, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return flowState{}, err
	}
	var st flowState
	if err := json.Unmarshal(b, &st); err != nil {
		return flowState{}, err
	}
	return st, nil
}

// ParseProvidersFromEnv reads the operator's env soup and produces
// a slice of ProviderConfig. Format:
//
//	RIVOLT_OIDC_PROVIDERS=google,github,authentik
//	RIVOLT_OIDC_GOOGLE_ISSUER=https://accounts.google.com
//	RIVOLT_OIDC_GOOGLE_CLIENT_ID=...
//	RIVOLT_OIDC_GOOGLE_CLIENT_SECRET=...
//	RIVOLT_OIDC_GOOGLE_DISPLAY_NAME=Google         # optional
//	RIVOLT_OIDC_GOOGLE_SCOPES=openid,email,profile # optional
//
//	RIVOLT_OIDC_GITHUB_KIND=oauth2-github          # required for GitHub
//	RIVOLT_OIDC_GITHUB_CLIENT_ID=...
//	RIVOLT_OIDC_GITHUB_CLIENT_SECRET=...
//	RIVOLT_OIDC_GITHUB_DISPLAY_NAME=GitHub         # optional
//
//	RIVOLT_OIDC_APPLE_KIND=apple                   # Sign in with Apple (apple.go)
//	RIVOLT_OIDC_APPLE_CLIENT_ID=...                # the Services ID
//	RIVOLT_OIDC_APPLE_TEAM_ID=...
//	RIVOLT_OIDC_APPLE_KEY_ID=...
//	RIVOLT_OIDC_APPLE_PRIVATE_KEY=-----BEGIN PRIVATE KEY-----...  # the .p8
//
// KIND defaults to "oidc". Set KIND=oauth2-github for GitHub (which
// doesn't issue ID tokens); ISSUER is ignored in that case. KIND=apple
// defaults ISSUER to https://appleid.apple.com and needs no
// CLIENT_SECRET (it is minted from the key).
//
// baseURL is the public origin Rivolt is reachable at; we build
// the redirect URL automatically as
// {baseURL}/api/auth/oidc/{name}/callback.
//
// Missing or empty RIVOLT_OIDC_PROVIDERS yields an empty slice
// (and OIDC stays disabled). Invalid per-provider config returns
// an error so a deploy fails fast rather than silently dropping a
// provider.
func ParseProvidersFromEnv(getenv func(string) string, baseURL string) ([]ProviderConfig, error) {
	list := strings.TrimSpace(getenv("RIVOLT_OIDC_PROVIDERS"))
	if list == "" {
		return nil, nil
	}
	bu := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if bu == "" {
		return nil, errors.New("RIVOLT_OIDC_PROVIDERS set but RIVOLT_BASE_URL is empty")
	}
	if _, err := url.Parse(bu); err != nil {
		return nil, fmt.Errorf("RIVOLT_BASE_URL invalid: %w", err)
	}
	var out []ProviderConfig
	seen := make(map[string]struct{})
	for _, raw := range strings.Split(list, ",") {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			return nil, fmt.Errorf("RIVOLT_OIDC_PROVIDERS lists %q twice", name)
		}
		seen[name] = struct{}{}
		prefix := "RIVOLT_OIDC_" + strings.ToUpper(name) + "_"
		kind := strings.ToLower(strings.TrimSpace(getenv(prefix + "KIND")))
		issuer := strings.TrimSpace(getenv(prefix + "ISSUER"))
		clientID := strings.TrimSpace(getenv(prefix + "CLIENT_ID"))
		clientSecret := strings.TrimSpace(getenv(prefix + "CLIENT_SECRET"))
		display := strings.TrimSpace(getenv(prefix + "DISPLAY_NAME"))
		scopesRaw := strings.TrimSpace(getenv(prefix + "SCOPES"))
		if kind != "" && kind != "oidc" && kind != "oauth2-github" && kind != kindApple {
			return nil, fmt.Errorf("%s_KIND %q: must be \"oidc\", \"oauth2-github\" or \"apple\"",
				strings.ToUpper(name), kind)
		}
		var teamID, keyID, p8 string
		if kind == kindApple {
			if issuer == "" {
				issuer = appleIssuer
			}
			teamID = strings.TrimSpace(getenv(prefix + "TEAM_ID"))
			keyID = strings.TrimSpace(getenv(prefix + "KEY_ID"))
			p8 = getenv(prefix + "PRIVATE_KEY")
			if teamID == "" || keyID == "" {
				return nil, fmt.Errorf("%s_TEAM_ID and %s_KEY_ID are required for KIND=apple",
					strings.ToUpper(name), strings.ToUpper(name))
			}
			if _, err := parseAppleKey(p8); err != nil {
				return nil, fmt.Errorf("%s_PRIVATE_KEY: %v", strings.ToUpper(name), err)
			}
		}
		if kind != "oauth2-github" && issuer == "" {
			return nil, fmt.Errorf("%s_ISSUER is empty", strings.ToUpper(name))
		}
		if clientID == "" {
			return nil, fmt.Errorf("%s_CLIENT_ID is empty", strings.ToUpper(name))
		}
		var scopes []string
		if scopesRaw != "" {
			for _, s := range strings.Split(scopesRaw, ",") {
				if t := strings.TrimSpace(s); t != "" {
					scopes = append(scopes, t)
				}
			}
		}
		out = append(out, ProviderConfig{
			Name:         name,
			Kind:         kind,
			DisplayName:  display,
			IssuerURL:    issuer,
			ClientID:     clientID,
			ClientSecret: clientSecret,
			RedirectURL:  bu + "/api/auth/oidc/" + name + "/callback",
			Scopes:       scopes,
			UsernameKey:  strings.EqualFold(strings.TrimSpace(getenv(prefix+"USERNAME_KEY")), "true"),

			AppleTeamID:     teamID,
			AppleKeyID:      keyID,
			ApplePrivateKey: p8,
		})
	}
	return out, nil
}
