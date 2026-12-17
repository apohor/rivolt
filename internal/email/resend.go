// Package email sends transactional mail over one of two HTTP
// providers, chosen by config: Resend (the original) or Cloudflare
// Email Sending.
//
// Rivolt previously had no direct email path — Kratos was the only
// component that talked to Resend, and it did so via SMTP. The
// signup-request approval flow needs Rivolt itself to send a one-off
// "you're in, here's your invite code" mail, so this package wraps the
// provider's REST endpoint with a tiny client.
//
// HTTP rather than SMTP keeps the dependency surface flat (no STARTTLS
// dance, no net/smtp). Config.Provider selects the backend; everything
// above Send (branding, the HA lease, metrics, the nil-client contract)
// is provider-independent and lives here, while the per-provider HTTP
// call and its error mapping live in sendResend / sendCloudflare.
package email

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/apohor/rivolt/internal/emailshell"
)

// Provider names for Config.Provider. An empty or unknown value falls
// back to Resend so a typo disables sending (nil client) rather than
// sending through the wrong backend.
const (
	ProviderResend     = "resend"
	ProviderCloudflare = "cloudflare"
)

// Counter is the metric-recording surface the Resend client uses
// without taking a hard dependency on internal/metrics (avoids a
// package-level import cycle: metrics imports nothing application,
// application imports metrics from main, email is a leaf).
// Implementations must be safe for concurrent use.
type Counter interface {
	IncEmailSend(provider, status string)
}

// Client sends through the configured provider: Resend
// (https://api.resend.com/emails) or Cloudflare Email Sending
// (POST /accounts/{id}/email/sending/send).
type Client struct {
	from     string
	hc       *http.Client
	counter  Counter
	provider string // ProviderResend or ProviderCloudflare
	// Resend transport.
	apiKey string
	base   string // Resend base URL; override target for tests
	// Cloudflare transport.
	cfAccountID string
	cfToken     string
	cfBase      string // Cloudflare API base URL; override target for tests
	// lease, when set (RIVOLT_LEASE_GUARD), is asked before every send; an error means this site does not hold the HA lease and nothing is sent.
	lease func(ctx context.Context) error
	// operatorTo is where operator notices go; empty means the From address.
	operatorTo string
}

// Config carries the construction parameters. From must be a verified
// sender on the active provider's account (e.g. "Rivolt
// <hello@rivolt.dev>"). Provider selects the backend (default Resend);
// supply the matching provider's credentials.
type Config struct {
	// Provider is "resend" (default) or "cloudflare". Anything else is
	// treated as "resend".
	Provider string
	From     string
	Counter  Counter // optional; nil is fine
	// APIKey is the Resend API key (Provider == resend).
	APIKey string
	// CFAccountID and CFAPIToken are the Cloudflare Email Sending
	// credentials (Provider == cloudflare): the account the sending
	// domain is onboarded on, and a token with the "Email Sending Write"
	// permission on that account.
	CFAccountID string
	CFAPIToken  string
	// OperatorNoticeTo, when set, receives operator notices (new access
	// request, Rivian sign-in finished) instead of the From address.
	OperatorNoticeTo string
}

// New returns a Client, or nil when the active provider's required
// fields are empty, so the caller can wire the dependency optionally
// without a separate "disabled" type. From is always required; a
// cloudflare provider additionally needs CFAccountID and CFAPIToken, a
// resend provider needs APIKey.
func New(cfg Config) *Client {
	if cfg.From == "" {
		return nil
	}
	provider := strings.ToLower(strings.TrimSpace(cfg.Provider))
	c := &Client{
		from:       cfg.From,
		hc:         &http.Client{Timeout: 10 * time.Second},
		counter:    cfg.Counter,
		operatorTo: strings.TrimSpace(cfg.OperatorNoticeTo),
	}
	switch provider {
	case ProviderCloudflare:
		if cfg.CFAPIToken == "" || cfg.CFAccountID == "" {
			return nil
		}
		c.provider = ProviderCloudflare
		c.cfAccountID = cfg.CFAccountID
		c.cfToken = cfg.CFAPIToken
		c.cfBase = "https://api.cloudflare.com/client/v4"
	default:
		// Resend, including an empty or unrecognised Provider.
		if cfg.APIKey == "" {
			return nil
		}
		c.provider = ProviderResend
		c.apiKey = cfg.APIKey
		c.base = "https://api.resend.com"
	}
	return c
}

// Message is the shape Resend's /emails endpoint accepts. Only the
// fields the signup-approval template needs are exposed.
type Message struct {
	To      string
	Subject string
	Text    string // plain-text body; rendered as-is
	HTML    string // optional emailshell HTML part; Send builds it from Text when absent or not in the shell
	// Headers are extra message headers passed through Resend's
	// `headers` object (List-Unsubscribe, List-Unsubscribe-Post). Names
	// and values containing CR or LF are dropped so a value can never
	// inject another header.
	Headers map[string]string
	// IdempotencyKey, when set, is sent as Resend's Idempotency-Key
	// header so a retried send of the same message is not delivered
	// twice. Cloudflare Email Sending has no equivalent header, so the
	// key is ignored under that provider.
	IdempotencyKey string
	// ReplyTo, when set, is sent as the provider's reply-to address
	// (Resend `reply_to`, Cloudflare `reply_to`). Empty means no
	// Reply-To header, so replies go to the From address.
	ReplyTo string
}

// ErrNotConfigured is returned by Send when called on a nil Client so
// admin handlers can branch cleanly ("email not configured — copy the
// code manually") without a separate has-email check at every site.
var ErrNotConfigured = errors.New("email: client not configured")

// FromAddress returns the bare email parsed out of the configured
// `Name <addr>` From string (e.g. "Rivolt <support@rivolt.dev>" →
// "support@rivolt.dev"). Empty when the client is nil or when the From
// has no angle-bracketed address. Used by admin notifications so the
// same env var that gates the verified sender also targets the
// admin's inbox — no second env var to keep in sync.
func (c *Client) FromAddress() string {
	if c == nil {
		return ""
	}
	if i := strings.LastIndexByte(c.from, '<'); i >= 0 {
		if j := strings.IndexByte(c.from[i+1:], '>'); j >= 0 {
			return strings.TrimSpace(c.from[i+1 : i+1+j])
		}
	}
	return strings.TrimSpace(c.from)
}

// OperatorAddress returns where operator notices go: the configured
// OperatorNoticeTo, else the From address (FromAddress). Empty when the
// client is nil.
func (c *Client) OperatorAddress() string {
	if c == nil {
		return ""
	}
	if c.operatorTo != "" {
		return c.operatorTo
	}
	return c.FromAddress()
}

// Send posts a single message through the active provider. Returns nil
// on success; the provider's body is surfaced verbatim in the error
// otherwise so admin logs can show why. The lease check, the nil-client
// contract and the branding shell are applied here, before the
// per-provider transport runs.
func (c *Client) Send(ctx context.Context, m Message) error {
	if c != nil && c.lease != nil {
		if err := c.lease(ctx); err != nil {
			return err
		}
	}
	if c == nil {
		// "not_configured" lands as its own status so the alert
		// rule can tell "we tried to email but no client wired"
		// from "we tried and the provider barked".
		return ErrNotConfigured
	}
	// Every message goes out in the Rivolt shell. A sender that has not built its own HTML part gets the plain text, word for word;
	// HTML that does not come from emailshell is replaced the same way, so no email can ship unbranded.
	if !emailshell.Branded(m.HTML) {
		m.HTML = emailshell.FromText(m.Subject, m.Text)
	}
	if c.provider == ProviderCloudflare {
		return c.sendCloudflare(ctx, m)
	}
	return c.sendResend(ctx, m)
}

// sendResend posts to Resend's /emails endpoint. m is already branded.
func (c *Client) sendResend(ctx context.Context, m Message) error {
	body := map[string]any{
		"from":    c.from,
		"to":      []string{m.To},
		"subject": m.Subject,
		"text":    m.Text,
	}
	body["html"] = m.HTML
	if rt := strings.TrimSpace(m.ReplyTo); rt != "" {
		body["reply_to"] = rt
	}
	if h := safeHeaders(m.Headers); len(h) > 0 {
		body["headers"] = h
	}
	buf, err := json.Marshal(body)
	if err != nil {
		c.observe("error")
		return fmt.Errorf("email: marshal: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/emails", bytes.NewReader(buf))
	if err != nil {
		c.observe("error")
		return fmt.Errorf("email: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	if k := strings.TrimSpace(m.IdempotencyKey); k != "" && !strings.ContainsAny(k, "\r\n") {
		req.Header.Set("Idempotency-Key", k)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		c.observe("error")
		return fmt.Errorf("email: post: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		c.observe("ok")
		return nil
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	// Rate-limit + quota signals get their own status so the
	// "approaching cap" alert can fire on the daily-volume
	// counter before we hit the actual wall.
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusPaymentRequired:
		c.observe("rate_limited")
	default:
		c.observe("error")
	}
	return fmt.Errorf("email: resend status %d: %s", resp.StatusCode, string(respBody))
}

// observe is the metric-emit shim; nil-safe so tests don't have to
// thread a counter through every fixture. The provider label is the
// active backend so one dashboard can show the cut-over.
func (c *Client) observe(status string) {
	if c == nil || c.counter == nil {
		return
	}
	prov := c.provider
	if prov == "" {
		prov = ProviderResend
	}
	c.counter.IncEmailSend(prov, status)
}

// safeHeaders drops empty names and any header whose name or value has
// a line break.
func safeHeaders(in map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		if k == "" || strings.ContainsAny(k, "\r\n:") || strings.ContainsAny(v, "\r\n") {
			continue
		}
		out[k] = v
	}
	return out
}

// WithLease installs the HA lease check (nil removes it). A refused send returns the check's error unchanged, so the caller's normal
// "send failed" path runs and nothing is delivered. Safe on a nil client.
func (c *Client) WithLease(check func(ctx context.Context) error) *Client {
	if c != nil {
		c.lease = check
	}
	return c
}
