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
)

// ErrRecipientRefused marks a send that Cloudflare refused because the
// recipient is on the suppression list or permanently bounced. Retrying
// cannot succeed until someone changes the address or the list, so callers
// treat it as final (test with errors.Is). Throttling (429), 5xx and
// transport errors never wrap it: those stay retryable.
var ErrRecipientRefused = errors.New("email: recipient refused (suppressed or permanently bounced)")

// cfCodeRecipientSuppressed is Cloudflare's error code
// email.sending.error.email.recipient_suppressed (HTTP 400).
const cfCodeRecipientSuppressed = 10205

// ErrClass names the kind of a send error for logs: "recipient_refused"
// (final: suppressed or permanently bounced) or "send_error" (anything
// else, which callers may retry).
func ErrClass(err error) string {
	if errors.Is(err, ErrRecipientRefused) {
		return "recipient_refused"
	}
	return "send_error"
}

// cfHasCode reports whether the response body's errors array carries code.
func cfHasCode(body []byte, code int) bool {
	var env cfResponse
	if json.Unmarshal(body, &env) != nil {
		return false
	}
	for _, e := range env.Errors {
		if e.Code == code {
			return true
		}
	}
	return false
}

// cfResponse is the envelope Cloudflare's Email Sending /send endpoint
// returns. A 200 with success:false, or a recipient that permanently
// bounced or was dropped as suppressed, is a delivery failure the
// caller must see (Resend surfaces the same as a non-2xx), so Send
// turns it into an error.
type cfResponse struct {
	Success bool `json:"success"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	Result struct {
		MessageID            string   `json:"message_id"`
		Delivered            []string `json:"delivered"`
		Queued               []string `json:"queued"`
		PermanentBounces     []string `json:"permanent_bounces"`
		SuppressedRecipients []string `json:"suppressed_recipients"`
	} `json:"result"`
}

// sendCloudflare posts to POST /accounts/{id}/email/sending/send. m is
// already branded. Fields are snake_case per the REST API; `from` and
// `reply_to` are address objects ({address,name}).
//
// The HA lease is checked in Send (resend.go) before this runs, so this
// outbound call is guarded like the Resend path; the leaseguard
// inventory marks it guarded:cloudflare for that reason.
func (c *Client) sendCloudflare(ctx context.Context, m Message) error {
	body := map[string]any{
		"from":    cfAddress(c.from),
		"to":      []string{m.To},
		"subject": m.Subject,
	}
	if m.Text != "" {
		body["text"] = m.Text
	}
	if m.HTML != "" {
		body["html"] = m.HTML
	}
	if rt := strings.TrimSpace(m.ReplyTo); rt != "" {
		body["reply_to"] = cfAddress(rt)
	}
	if h := safeHeaders(m.Headers); len(h) > 0 {
		body["headers"] = h
	}
	buf, err := json.Marshal(body)
	if err != nil {
		c.observe("error")
		return fmt.Errorf("email: marshal: %w", err)
	}
	url := c.cfBase + "/accounts/" + c.cfAccountID + "/email/sending/send"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		c.observe("error")
		return fmt.Errorf("email: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.cfToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		c.observe("error")
		return fmt.Errorf("email: post: %w", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))

	// Throttling (HTTP 429, code 10004) gets its own status so the same
	// "approaching cap" alert fires as under Resend's 429/402.
	if resp.StatusCode == http.StatusTooManyRequests {
		c.observe("rate_limited")
		return fmt.Errorf("email: cloudflare status %d: %s", resp.StatusCode, string(respBody))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode < 500 && cfHasCode(respBody, cfCodeRecipientSuppressed) {
			c.observe("refused")
			return fmt.Errorf("%w: cloudflare status %d: %s", ErrRecipientRefused, resp.StatusCode, string(respBody))
		}
		c.observe("error")
		return fmt.Errorf("email: cloudflare status %d: %s", resp.StatusCode, string(respBody))
	}

	var env cfResponse
	if err := json.Unmarshal(respBody, &env); err != nil {
		c.observe("error")
		return fmt.Errorf("email: cloudflare: decode response: %w", err)
	}
	if !env.Success {
		for _, e := range env.Errors {
			if e.Code == cfCodeRecipientSuppressed {
				c.observe("refused")
				return fmt.Errorf("%w: %s", ErrRecipientRefused, cfErrorText(env.Errors, respBody))
			}
		}
		c.observe("error")
		return fmt.Errorf("email: cloudflare: %s", cfErrorText(env.Errors, respBody))
	}
	// 200 with a recipient that bounced or was suppressed: not delivered.
	if len(env.Result.PermanentBounces) > 0 || len(env.Result.SuppressedRecipients) > 0 {
		c.observe("refused")
		return fmt.Errorf("%w: not delivered (bounced=%v suppressed=%v)", ErrRecipientRefused,
			env.Result.PermanentBounces, env.Result.SuppressedRecipients)
	}
	c.observe("ok")
	return nil
}

// cfAddress turns a `Name <addr>` or bare `addr` string into
// Cloudflare's address object. The display name is omitted when absent
// so a bare address sends on its own.
func cfAddress(s string) map[string]any {
	addr, name := splitFrom(s)
	out := map[string]any{"address": addr}
	if name != "" {
		out["name"] = name
	}
	return out
}

// splitFrom parses "Name <addr>" into its address and display name;
// a bare "addr" yields an empty name. Surrounding quotes on the name
// are trimmed.
func splitFrom(from string) (addr, name string) {
	from = strings.TrimSpace(from)
	if i := strings.LastIndexByte(from, '<'); i >= 0 {
		if j := strings.IndexByte(from[i+1:], '>'); j >= 0 {
			addr = strings.TrimSpace(from[i+1 : i+1+j])
			name = strings.Trim(strings.TrimSpace(from[:i]), `"`)
			return addr, name
		}
	}
	return from, ""
}

// cfErrorText renders Cloudflare's errors array (code + message) for the
// Send error, falling back to the raw body when it is empty.
func cfErrorText(errs []struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}, raw []byte) string {
	if len(errs) == 0 {
		return string(raw)
	}
	parts := make([]string, 0, len(errs))
	for _, e := range errs {
		parts = append(parts, fmt.Sprintf("%d %s", e.Code, e.Message))
	}
	return strings.Join(parts, "; ")
}
