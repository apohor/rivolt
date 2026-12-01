package stripebill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultAPIBase is Stripe's REST API. Tests point Client.BaseURL at a local fake.
const DefaultAPIBase = "https://api.stripe.com"

// Client is the little of Stripe's REST API Rivolt calls: Checkout Sessions, Customer Portal sessions and Prices. Plain net/http with
// form-encoded bodies, the way Stripe documents it, so the whole thing is testable against a fake server. The secret key is sent only to
// BaseURL, as a Bearer token, and is never logged or returned in an error.
type Client struct {
	BaseURL   string // default DefaultAPIBase
	SecretKey string
	HTTP      *http.Client // default: 10 s timeout
	// Lease, when set (RIVOLT_LEASE_GUARD), is asked before every request, reads and writes; an error means this site does not hold the HA
	// lease and nothing is sent. A webhook handler that gets it must answer non-2xx so Stripe retries.
	Lease func(ctx context.Context) error

	mu     sync.Mutex
	prices map[string]Price
}

// Price is the part of a Stripe Price Rivolt shows in the consent line.
type Price struct {
	ID         string
	UnitAmount int64  // minor units (cents)
	Currency   string // lower case
	Interval   string // month or year
}

// Error is a refusal from Stripe. Message is Stripe's own text; it is kept off every log line and queue row (see Error) and never shown to the user.
type Error struct {
	Status  int
	Code    string
	Message string
}

// Error is the status and Stripe's error code only. Stripe's free-text message can echo what was sent (an email, a name, a key), so it is not
// part of the text that goes to logs or into the retry queue; it stays in the Message field for a debugger.
func (e *Error) Error() string { return fmt.Sprintf("stripe: %d %s", e.Status, safeCode(e.Code)) }

// safeCode keeps a Stripe error code to the characters Stripe uses (lower-case letters, digits, underscore), so nothing else can ride in it.
func safeCode(c string) string {
	if c == "" || len(c) > 64 {
		return "error"
	}
	for _, r := range c {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return "error"
		}
	}
	return c
}

// ErrNotConfigured is a client with no secret key.
var ErrNotConfigured = errors.New("stripe: no secret key configured")

func (c *Client) httpc() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (c *Client) base() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	return DefaultAPIBase
}

// APIVersion is the one Stripe API version every outbound call pins. It is the version the preview Stripe account's default was on when billing
// was exercised end to end (Checkout, the webhooks, the portal, the cancel and void paths), so the shapes read below match it. Responses of a
// webhook delivery use the webhook ENDPOINT's version, not this header: that endpoint must be on the same version (the structs in events.go
// read both the pre-basil and basil+ subscription period fields, and only id/customer/refunded of a Charge). To move versions, change this
// constant and re-run the sandbox replay (sandbox_test.go) and the webhook fixtures.
const APIVersion = "2026-10-28.endive"

// do sends one request. form is the url-encoded body of a POST (nil for GET); idem, when set, is the Idempotency-Key.
func (c *Client) do(ctx context.Context, method, path string, form url.Values, idem string, out any) error {
	if c == nil || c.SecretKey == "" {
		return ErrNotConfigured
	}
	if c.Lease != nil {
		if err := c.Lease(ctx); err != nil {
			return err
		}
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base()+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.SecretKey)
	// Every call pins the same API version, never the account's default: the owner can change that in the dashboard, and the shapes read here
	// (see APIVersion) were verified against this one.
	req.Header.Set("Stripe-Version", APIVersion)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	resp, err := c.httpc().Do(req)
	if err != nil {
		// The request URL is not part of the message (a *url.Error carries it); the key never is.
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("stripe: request failed: %w", ue.Err)
		}
		return errors.New("stripe: request failed")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		code := e.Error.Code
		if code == "" {
			code = e.Error.Type
		}
		return &Error{Status: resp.StatusCode, Code: code, Message: e.Error.Message}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// CheckoutSessionURL creates a Checkout Session and returns the hosted page's URL.
func (c *Client) CheckoutSessionURL(ctx context.Context, form url.Values, idem string) (string, error) {
	var out struct {
		URL string `json:"url"`
	}
	if err := c.do(ctx, http.MethodPost, "/v1/checkout/sessions", form, idem, &out); err != nil {
		return "", err
	}
	if out.URL == "" {
		return "", errors.New("stripe: the Checkout Session has no url")
	}
	return out.URL, nil
}

// PortalSessionURL creates a Customer Portal session for a customer and returns its URL.
func (c *Client) PortalSessionURL(ctx context.Context, customer, returnURL string) (string, error) {
	var out struct {
		URL string `json:"url"`
	}
	form := url.Values{"customer": {customer}, "return_url": {returnURL}}
	if err := c.do(ctx, http.MethodPost, "/v1/billing_portal/sessions", form, "", &out); err != nil {
		return "", err
	}
	if out.URL == "" {
		return "", errors.New("stripe: the portal session has no url")
	}
	return out.URL, nil
}

// Price reads a Price (cached for the life of the process: a price's amount and interval do not change; a new price is a new id).
func (c *Client) Price(ctx context.Context, id string) (Price, error) {
	c.mu.Lock()
	if p, ok := c.prices[id]; ok {
		c.mu.Unlock()
		return p, nil
	}
	c.mu.Unlock()
	var out struct {
		ID         string `json:"id"`
		UnitAmount int64  `json:"unit_amount"`
		Currency   string `json:"currency"`
		Recurring  struct {
			Interval string `json:"interval"`
		} `json:"recurring"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/prices/"+url.PathEscape(id), nil, "", &out); err != nil {
		return Price{}, err
	}
	p := Price{ID: out.ID, UnitAmount: out.UnitAmount, Currency: strings.ToLower(out.Currency), Interval: out.Recurring.Interval}
	if p.ID == "" || p.UnitAmount <= 0 || p.Interval == "" {
		return Price{}, fmt.Errorf("stripe: price %s is not a recurring price with an amount", id)
	}
	c.mu.Lock()
	if c.prices == nil {
		c.prices = map[string]Price{}
	}
	c.prices[id] = p
	c.mu.Unlock()
	return p, nil
}

// CancelSubscriptionIfUnpaid cancels one subscription at once (no proration, no invoice) only while Stripe still reports it past_due or
// unpaid, and says whether it did. A subscription that was paid since, was cancelled already, or is gone is left alone. Used when the payment
// grace ends: it never touches another subscription of the same customer.
func (c *Client) CancelSubscriptionIfUnpaid(ctx context.Context, sub string) (bool, error) {
	var out struct {
		Status string `json:"status"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/subscriptions/"+url.PathEscape(sub), nil, "", &out); err != nil {
		var se *Error
		if errors.As(err, &se) && se.Status == http.StatusNotFound {
			return false, nil
		}
		return false, err
	}
	if out.Status != "past_due" && out.Status != "unpaid" {
		return false, nil
	}
	form := url.Values{"invoice_now": {"false"}, "prorate": {"false"}}
	if err := c.do(ctx, http.MethodDelete, "/v1/subscriptions/"+url.PathEscape(sub)+"?"+form.Encode(), nil, "", nil); err != nil {
		var se *Error
		if errors.As(err, &se) && se.Status == http.StatusNotFound {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// CancelCustomerSubscriptions cancels, at once and without proration or an invoice, every subscription of a customer that is not already
// over, and returns how many it cancelled. A customer Stripe does not know (404) has nothing to cancel. Idempotent: a subscription
// cancelled by an earlier attempt is no longer listed as live. Used when an account is deleted: a deleted account is never charged again.
func (c *Client) CancelCustomerSubscriptions(ctx context.Context, customer string) (int, error) {
	cancelled := 0
	after := ""
	for page := 0; page < 20; page++ {
		path := "/v1/subscriptions?limit=100&status=all&customer=" + url.QueryEscape(customer)
		if after != "" {
			path += "&starting_after=" + url.QueryEscape(after)
		}
		var list struct {
			Data []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"data"`
			HasMore bool `json:"has_more"`
		}
		if err := c.do(ctx, http.MethodGet, path, nil, "", &list); err != nil {
			var se *Error
			if errors.As(err, &se) && se.Status == http.StatusNotFound {
				return cancelled, nil
			}
			return cancelled, err
		}
		for _, s := range list.Data {
			after = s.ID
			if s.Status == "canceled" || s.Status == "incomplete_expired" {
				continue
			}
			form := url.Values{"invoice_now": {"false"}, "prorate": {"false"}}
			if err := c.do(ctx, http.MethodDelete, "/v1/subscriptions/"+url.PathEscape(s.ID)+"?"+form.Encode(), nil, "", nil); err != nil {
				var se *Error
				if errors.As(err, &se) && se.Status == http.StatusNotFound {
					continue // gone between the list and the cancel
				}
				return cancelled, err
			}
			cancelled++
		}
		if !list.HasMore {
			return cancelled, nil
		}
	}
	return cancelled, errors.New("stripe: more than 2000 subscriptions on one customer")
}

// ErrOpenItems means a customer still has an open (unpaid) invoice or an unresolved dispute, so it is not deleted yet: Stripe needs the
// customer to settle those, and deleting it would orphan them. The caller retries later; it never gives up on the deletion.
var ErrOpenItems = errors.New("stripe: the customer has an open invoice or an unresolved dispute")

// openDisputeStatuses are the dispute states that are still being decided.
var openDisputeStatuses = map[string]bool{"needs_response": true, "under_review": true, "warning_needs_response": true, "warning_under_review": true}

// DeleteCustomerIfClear deletes the Stripe customer object (its name, email and address with it) once nothing is open on it: no unpaid
// invoice and no unresolved dispute (ErrOpenItems otherwise, nothing deleted). Stripe keeps the invoices and charges for its own compliance
// after a customer is deleted. An unknown customer (404) is already gone. Idempotent.
func (c *Client) DeleteCustomerIfClear(ctx context.Context, customer string) error {
	q := url.QueryEscape(customer)
	var inv struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/invoices?limit=1&status=open&customer="+q, nil, "", &inv); err != nil {
		return treatMissing(err)
	}
	if len(inv.Data) > 0 {
		return ErrOpenItems
	}
	after := ""
	for page := 0; page < 20; page++ {
		path := "/v1/charges?limit=100&customer=" + q
		if after != "" {
			path += "&starting_after=" + url.QueryEscape(after)
		}
		var ch struct {
			Data []struct {
				ID       string `json:"id"`
				Disputed bool   `json:"disputed"`
			} `json:"data"`
			HasMore bool `json:"has_more"`
		}
		if err := c.do(ctx, http.MethodGet, path, nil, "", &ch); err != nil {
			return treatMissing(err)
		}
		for _, charge := range ch.Data {
			after = charge.ID
			if !charge.Disputed {
				continue
			}
			var dl struct {
				Data []struct {
					Status string `json:"status"`
				} `json:"data"`
			}
			if err := c.do(ctx, http.MethodGet, "/v1/disputes?limit=100&charge="+url.QueryEscape(charge.ID), nil, "", &dl); err != nil {
				return err
			}
			for _, d := range dl.Data {
				if openDisputeStatuses[d.Status] {
					return ErrOpenItems
				}
			}
		}
		if !ch.HasMore {
			break
		}
	}
	return treatMissing(c.do(ctx, http.MethodDelete, "/v1/customers/"+url.PathEscape(customer), nil, "", nil))
}

// treatMissing turns Stripe's 404 (the customer is already gone) into success.
func treatMissing(err error) error {
	var se *Error
	if errors.As(err, &se) && se.Status == http.StatusNotFound {
		return nil
	}
	return err
}

// inFlightCheck reports whether a payment against the invoice may be moving money: one of its PaymentIntents is processing or awaiting capture.
// Since API version 2025-03-31 an invoice no longer carries its payment_intent: its payments are InvoicePayment objects, each naming a
// PaymentIntent. Any failure to find out counts as in flight (the invoice is left open and retried), never as clear.
func inFlightCheck(ctx context.Context, c *Client, invoice string) bool {
	var pays struct {
		Data []struct {
			Status  string `json:"status"`
			Payment struct {
				Type          string `json:"type"`
				PaymentIntent string `json:"payment_intent"`
			} `json:"payment"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/invoice_payments?limit=100&invoice="+url.QueryEscape(invoice), nil, "", &pays); err != nil {
		return true
	}
	for _, p := range pays.Data {
		if p.Payment.Type != "payment_intent" || p.Payment.PaymentIntent == "" {
			continue
		}
		var pi struct {
			Status string `json:"status"`
		}
		if err := c.do(ctx, http.MethodGet, "/v1/payment_intents/"+url.PathEscape(p.Payment.PaymentIntent), nil, "", &pi); err != nil {
			return true
		}
		if pi.Status == "processing" || pi.Status == "requires_capture" {
			return true
		}
	}
	return false
}

// VoidedInvoice is one invoice voided for a deleted account: the audit record (ids and amounts only, nothing that names a person).
type VoidedInvoice struct {
	ID          string
	AmountCents int64 // the subtotal before tax
	Currency    string
}

// LeftInvoice is an open invoice that was NOT voided and why; it holds the customer record back until a person decides.
type LeftInvoice struct {
	ID     string
	Reason string // paid, payment_in_flight, over_cap, currency
}

// CloseReport is what closing a customer did to its open invoices.
type CloseReport struct {
	Voided []VoidedInvoice
	Left   []LeftInvoice
}

// VoidCap is the most an open invoice may be, before tax, for it to be voided without a person: the Pro annual price. A deleted account's
// last renewal invoice is at most one year; anything larger is not a renewal and stays for a human. The zero value voids nothing.
type VoidCap struct {
	Cents    int64
	Currency string // lower case
}

// VoidOpenInvoices voids the invoices still open on a customer whose account is deleted. A deleted account will not pay, and an open invoice
// would hold the customer record (its name, email and address) in Stripe for ever. The caller has already cancelled the subscriptions, so
// nothing new accrues. Only an invoice Stripe reports as status=open that nothing has been paid on (amount_paid 0), with no payment in flight
// (a PaymentIntent processing or awaiting capture, read from the invoice's InvoicePayments),
// whose subtotal before tax is within cap (same currency), is voided; every other open invoice is returned in Left and stays open, which holds
// the customer record back (DeleteCustomerIfClear, ErrOpenItems) and so keeps the cancel queued for a person. A refund is never made. Idempotent:
// an invoice that is already void is fine. At most one page (100) per call; a leftover is handled by the next retry.
func (c *Client) VoidOpenInvoices(ctx context.Context, customer string, limit VoidCap) (CloseReport, error) {
	var rep CloseReport
	var inv struct {
		Data []struct {
			ID         string `json:"id"`
			Status     string `json:"status"`
			AmountPaid int64  `json:"amount_paid"`
			Subtotal   int64  `json:"subtotal"`
			Currency   string `json:"currency"`
		} `json:"data"`
	}
	path := "/v1/invoices?limit=100&status=open&customer=" + url.QueryEscape(customer)
	if err := c.do(ctx, http.MethodGet, path, nil, "", &inv); err != nil {
		return rep, treatMissing(err)
	}
	for _, in := range inv.Data {
		if in.Status != "open" {
			continue
		}
		cur := strings.ToLower(in.Currency)
		switch {
		case in.AmountPaid != 0:
			rep.Left = append(rep.Left, LeftInvoice{ID: in.ID, Reason: "paid"})
			continue
		case inFlightCheck(ctx, c, in.ID):
			rep.Left = append(rep.Left, LeftInvoice{ID: in.ID, Reason: "payment_in_flight"})
			continue
		case limit.Cents <= 0 || cur != limit.Currency:
			rep.Left = append(rep.Left, LeftInvoice{ID: in.ID, Reason: "currency"})
			continue
		case in.Subtotal > limit.Cents:
			rep.Left = append(rep.Left, LeftInvoice{ID: in.ID, Reason: "over_cap"})
			continue
		}
		err := c.do(ctx, http.MethodPost, "/v1/invoices/"+url.PathEscape(in.ID)+"/void", url.Values{}, "rivolt-void-"+in.ID, nil)
		if err != nil {
			if treatMissing(err) == nil {
				continue // already gone
			}
			// A void refused because the invoice is no longer open: fine if it is void now (an earlier attempt, or the webhook of one), else an error.
			var se *Error
			if errors.As(err, &se) && se.Status == http.StatusBadRequest {
				var cur2 struct {
					Status string `json:"status"`
				}
				if gerr := c.do(ctx, http.MethodGet, "/v1/invoices/"+url.PathEscape(in.ID), nil, "", &cur2); gerr == nil && cur2.Status == "void" {
					continue
				}
			}
			return rep, err
		}
		rep.Voided = append(rep.Voided, VoidedInvoice{ID: in.ID, AmountCents: in.Subtotal, Currency: cur})
	}
	return rep, nil
}

// CloseCustomer is everything the deletion of an account asks of Stripe, in this order: cancel the subscriptions, void the invoices still open
// that are safe to void (see VoidOpenInvoices; the report goes to the audit log), then delete the customer record once nothing is open (a
// part-paid or over-cap invoice, a payment in flight or an unresolved dispute holds it back: ErrOpenItems). Idempotent, so a retry repeats it.
func (c *Client) CloseCustomer(ctx context.Context, customer string, limit VoidCap) (CloseReport, error) {
	if _, err := c.CancelCustomerSubscriptions(ctx, customer); err != nil {
		return CloseReport{}, err
	}
	rep, err := c.VoidOpenInvoices(ctx, customer, limit)
	if err != nil {
		return rep, err
	}
	return rep, c.DeleteCustomerIfClear(ctx, customer)
}

// WebhookEndpoint is the part of a Stripe webhook endpoint the launch preflight reads: its API version (what its event payloads are shaped by)
// and whether it is enabled. No URL, no secret.
type WebhookEndpoint struct {
	APIVersion string
	Enabled    bool
}

// WebhookEndpoints lists the account's webhook endpoints (read-only; a restricted key needs read access on Webhook endpoints).
func (c *Client) WebhookEndpoints(ctx context.Context) ([]WebhookEndpoint, error) {
	var out struct {
		Data []struct {
			APIVersion string `json:"api_version"`
			Status     string `json:"status"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/webhook_endpoints?limit=100", nil, "", &out); err != nil {
		return nil, err
	}
	eps := make([]WebhookEndpoint, 0, len(out.Data))
	for _, e := range out.Data {
		eps = append(eps, WebhookEndpoint{APIVersion: e.APIVersion, Enabled: e.Status == "enabled"})
	}
	return eps, nil
}

// PortalFacts is what the default Customer Portal configuration says about the things the launch pre-flight checks. Booleans only.
type PortalFacts struct {
	Found               bool // a default configuration exists
	TermsSet            bool // business_profile.terms_of_service_url
	PrivacySet          bool // business_profile.privacy_policy_url
	PaymentMethodUpdate bool // features.payment_method_update.enabled
}

// PortalFacts reads the default Customer Portal configuration (read-only). A key without the permission gets a *Error.
func (c *Client) PortalFacts(ctx context.Context) (PortalFacts, error) {
	var out struct {
		Data []struct {
			BusinessProfile struct {
				Terms   string `json:"terms_of_service_url"`
				Privacy string `json:"privacy_policy_url"`
			} `json:"business_profile"`
			Features struct {
				PaymentMethodUpdate struct {
					Enabled bool `json:"enabled"`
				} `json:"payment_method_update"`
			} `json:"features"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/billing_portal/configurations?is_default=true&limit=1", nil, "", &out); err != nil {
		return PortalFacts{}, err
	}
	if len(out.Data) == 0 {
		return PortalFacts{}, nil
	}
	d := out.Data[0]
	return PortalFacts{Found: true, TermsSet: d.BusinessProfile.Terms != "", PrivacySet: d.BusinessProfile.Privacy != "", PaymentMethodUpdate: d.Features.PaymentMethodUpdate.Enabled}, nil
}

// PriceMode reads a Price's live-mode and active flags (read-only): which Stripe mode the key and the price are in.
func (c *Client) PriceMode(ctx context.Context, id string) (live, active bool, err error) {
	var out struct {
		Live   bool `json:"livemode"`
		Active bool `json:"active"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/prices/"+url.PathEscape(id), nil, "", &out); err != nil {
		return false, false, err
	}
	return out.Live, out.Active, nil
}

// enabledMethods are the payment method types a payment method configuration object has on (display preference on and available), sorted.
func enabledMethods(cfg map[string]json.RawMessage) []string {
	var methods []string
	for name, raw := range cfg {
		var m struct {
			Available         bool `json:"available"`
			DisplayPreference struct {
				Value string `json:"value"`
			} `json:"display_preference"`
		}
		// Scalars (id, object, name, ...) do not unmarshal into an object and are skipped; a method is an object with a display preference.
		if json.Unmarshal(raw, &m) != nil || m.DisplayPreference.Value == "" {
			continue
		}
		if m.Available && m.DisplayPreference.Value == "on" {
			methods = append(methods, name)
		}
	}
	sort.Strings(methods)
	return methods
}

// EnabledCheckoutMethods reads the account's DEFAULT payment method configuration (read-only) and returns the payment method types it
// offers, sorted. Our Checkout sessions do not use it (they name their own, see PaymentMethodConfiguration), but the Customer Portal's
// update-payment-method follows it. found is false when there is no default.
func (c *Client) EnabledCheckoutMethods(ctx context.Context) (methods []string, found bool, err error) {
	var out struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/payment_method_configurations?limit=20", nil, "", &out); err != nil {
		return nil, false, err
	}
	for _, cfg := range out.Data {
		var def bool
		if raw, ok := cfg["is_default"]; ok {
			_ = json.Unmarshal(raw, &def)
		}
		if def {
			return enabledMethods(cfg), true, nil
		}
	}
	return nil, false, nil
}

// PaymentMethodConfig is what the launch pre-flight reads of a payment method configuration.
type PaymentMethodConfig struct {
	Active  bool
	Live    bool     // livemode: a test configuration cannot serve a live key, nor the reverse
	Methods []string // the payment method types it has on, sorted
}

// PaymentMethodConfiguration reads one payment method configuration (read-only). found is false when Stripe has no such configuration.
func (c *Client) PaymentMethodConfiguration(ctx context.Context, id string) (cfg PaymentMethodConfig, found bool, err error) {
	var obj map[string]json.RawMessage
	if err := c.do(ctx, http.MethodGet, "/v1/payment_method_configurations/"+url.PathEscape(id), nil, "", &obj); err != nil {
		var se *Error
		if errors.As(err, &se) && se.Status == http.StatusNotFound {
			return PaymentMethodConfig{}, false, nil
		}
		return PaymentMethodConfig{}, false, err
	}
	if raw, ok := obj["active"]; ok {
		_ = json.Unmarshal(raw, &cfg.Active)
	}
	if raw, ok := obj["livemode"]; ok {
		_ = json.Unmarshal(raw, &cfg.Live)
	}
	cfg.Methods = enabledMethods(obj)
	return cfg, true, nil
}

// TaxActive reads Stripe Tax's settings status (read-only): "active" means the head office address and default tax behaviour are set up and
// automatic tax can be used in this mode. Anything else (pending, or no settings) is false.
func (c *Client) TaxActive(ctx context.Context) (bool, error) {
	var out struct {
		Status string `json:"status"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/tax/settings", nil, "", &out); err != nil {
		return false, err
	}
	return out.Status == "active", nil
}

// CustomerCountry reads the country (two letters) of a customer's address (read-only); "" when it has none.
func (c *Client) CustomerCountry(ctx context.Context, customer string) (string, error) {
	var out struct {
		Address struct {
			Country string `json:"country"`
		} `json:"address"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/customers/"+url.PathEscape(customer), nil, "", &out); err != nil {
		return "", err
	}
	return strings.ToUpper(strings.TrimSpace(out.Address.Country)), nil
}
