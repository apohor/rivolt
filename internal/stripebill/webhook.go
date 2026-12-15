package stripebill

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/entitlements"

	"github.com/apohor/rivolt/internal/db"
)

// MaxBodyBytes caps a webhook body: Stripe events are a few KB.
const MaxBodyBytes = 1 << 20

// MetadataUserID is the key Rivolt puts the account's id under in a subscription's metadata (Checkout's subscription_data.metadata, part
// b), so a subscription event resolves its account on its own, whatever order Stripe delivers the events in.
const MetadataUserID = "rivolt_user_id"

// EventRetention is how long event ids are kept: Stripe retries a failed delivery for about three days, so a month is ample.
const EventRetention = 30 * 24 * time.Hour

// PurgeEvents deletes event ids older than the retention (the existing retention job calls it daily).
func PurgeEvents(ctx context.Context, d *sql.DB) (int64, error) {
	res, err := d.ExecContext(ctx, `DELETE FROM stripe_events WHERE received_at < now() - make_interval(secs => $1)`, EventRetention.Seconds())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ErrUnmapped is an event for an account Rivolt cannot find (yet). It is answered 500 so Stripe retries for days: Stripe does not order
// its events, and a subscription event can arrive before the checkout.session.completed that links its customer.
var ErrUnmapped = errors.New("stripe: no account for the event yet")

// UnmappedMaxAge is how long an unmapped event keeps being retried. The race it exists for (a subscription event before the checkout event
// that links the customer) resolves in seconds to minutes; a subscription that is not Rivolt's would only retry for days.
const UnmappedMaxAge = 24 * time.Hour

// unmapped is the answer for an event with no account: ErrUnmapped (a 500, Stripe retries) while the event is younger than UnmappedMaxAge,
// else OutcomeUnmappedExpired (acknowledged, with a WARN carrying the event id, type and age only).
func (h *Handler) unmapped(ev Event) (string, error) {
	if ev.Created > 0 {
		if age := h.now().Sub(time.Unix(ev.Created, 0)); age > UnmappedMaxAge {
			if h.Log != nil {
				h.Log.Warn("stripe webhook: unmapped event is too old to retry; acknowledged", "event", ev.ID, "type", ev.Type, "age", age.Round(time.Minute).String())
			}
			return OutcomeUnmappedExpired, nil
		}
	}
	h.observe(ev.Type, OutcomeUnmapped)
	return "", ErrUnmapped
}

// Handler is POST /api/billing/stripe/webhook. It verifies the signature, then applies the event in ONE transaction that also records the
// event id, so a retried or replayed delivery changes nothing, and a delivery that fails halfway is rolled back whole (claim included) and
// answered 500 so Stripe retries it. Entitlements are written only here (and by the founding grant, the trial and admin grants).
type Handler struct {
	DB     *sql.DB // the system pool: the webhook has no signed-in user
	Secret string  // the endpoint's signing secret
	// ObserveLag is told how long after Stripe created an event it was received (the event's own created time against this server's clock).
	// OnBilling is told a billing moment an operator may want to see ("payment_failed": a subscription went past due). Counts only.
	ObserveLag func(time.Duration)
	OnBilling  func(kind string)
	// Invalidate drops the account's cached plan on this pod (the others see it within the plan cache's TTL).
	Invalidate func(uuid.UUID)
	Now        func() time.Time
	Log        *slog.Logger
	// Lease, when set (RIVOLT_LEASE_GUARD), is asked before an event is applied: an error means this site does not hold the HA lease, so the
	// delivery is answered 503 and recorded nowhere, and Stripe retries it (later, at the site that holds the lease). It is checked BEFORE the
	// event is stored: a stored event is a duplicate on retry, and its follow-up Stripe calls would be lost.
	Lease func(ctx context.Context) error
	// Observe, when set, is told each event's outcome: applied, duplicate, ignored (a type or state that changes nothing), unmapped (no
	// account for the object), stale (older than what was applied), or rejected (bad signature). A fixed vocabulary; no user data.
	Observe func(eventType, outcome string)
	// Countries reads a customer's billing country for the US-only check on subscription changes (nil: only Checkout's own country is
	// checked). OnNonUS is told each billing country that is not the US, the code only: for the counter. Neither ever changes what the
	// event does: a non-US account still gets Pro, and the operator is told (see checkCountry).
	Countries interface {
		CustomerCountry(ctx context.Context, customer string) (string, error)
	}
	OnNonUS func(country string)
	// Canceller ends a refunded customer's subscriptions at once, right after the refund is applied (nil: the queued cancel, which the retrier
	// runs, does it). A failure leaves the queued cancel for the retrier, which counts it for the RivoltStripeCancel alerts.
	Canceller interface {
		CancelCustomerSubscriptions(ctx context.Context, customer string) (int, error)
	}
	// seen remembers the (customer, country) pairs already reported by this process, so a customer whose subscription changes every month is
	// reported once, not at each event.
	seen sync.Map
}

// Outcomes.
const (
	OutcomeApplied   = "applied"
	OutcomeDuplicate = "duplicate"
	OutcomeIgnored   = "ignored"
	OutcomeUnmapped  = "unmapped"
	// OutcomeUnmappedExpired: an unmapped event older than UnmappedMaxAge, acknowledged. Nothing repairs a dropped event (no reconcile job), so
	// any of these is alerted on.
	OutcomeUnmappedExpired = "unmapped_expired"
	OutcomeStale           = "stale"
	OutcomeRejected        = "rejected"
	// OutcomeProbe: the launch pre-flight's own unsigned POST (it must see a 400). It names itself with ProbeHeader and carries no Stripe-Signature,
	// so it can never be a real delivery; counted apart so a few pre-flights an hour do not trip RivoltStripeWebhookRejected (three refused in an
	// hour with none applied, which is what a mismatched signing secret looks like). A request with a Stripe-Signature that fails to verify, or one
	// with no signature and no probe header (a scanner, or a proxy that strips the header), is still "rejected".
	OutcomeProbe = "probe"
)

// ProbeHeader and ProbeValue mark the launch pre-flight's unsigned POST (internal/preflight sends them).
const (
	ProbeHeader = "X-Rivolt-Probe"
	ProbeValue  = "preflight"
)

// MetricTypes are the event types the endpoint handles, as the metric labels them; any other type is "other", and a delivery rejected before
// its type is known is "none". MetricOutcomes are the outcomes. Both are fixed sets, so the label cardinality is bounded by this package.
var (
	MetricTypes    = []string{"checkout.session.completed", "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted", "charge.refunded", "other", "none"}
	MetricOutcomes = []string{OutcomeApplied, OutcomeDuplicate, OutcomeIgnored, OutcomeUnmapped, OutcomeUnmappedExpired, OutcomeStale, OutcomeRejected, OutcomeProbe}
)

// MetricType is the label for an event type.
func MetricType(t string) string {
	if t == "" {
		return "none"
	}
	for _, k := range MetricTypes {
		if k == t {
			return t
		}
	}
	return "other"
}

func (h *Handler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *Handler) observe(typ, outcome string) {
	if h.Observe != nil {
		h.Observe(typ, outcome)
	}
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	if r.Header.Get(ProbeHeader) == ProbeValue && r.Header.Get("Stripe-Signature") == "" {
		h.observe("", OutcomeProbe) // the pre-flight's own probe: still refused, counted apart
		http.Error(w, "invalid signature", http.StatusBadRequest)
		return
	}
	if err := VerifySignature(body, r.Header.Get("Stripe-Signature"), h.Secret, h.now(), SignatureTolerance); err != nil {
		h.observe("", OutcomeRejected)
		if h.Log != nil {
			h.Log.Warn("stripe webhook: signature rejected", "err", err.Error())
		}
		http.Error(w, "invalid signature", http.StatusBadRequest)
		return
	}
	var ev Event
	if err := json.Unmarshal(body, &ev); err != nil || ev.ID == "" || ev.Type == "" {
		http.Error(w, "bad event", http.StatusBadRequest)
		return
	}
	if h.ObserveLag != nil && ev.Created > 0 {
		h.ObserveLag(h.now().Sub(time.Unix(ev.Created, 0)))
	}
	if h.Lease != nil {
		if err := h.Lease(r.Context()); err != nil {
			http.Error(w, "retry", http.StatusServiceUnavailable)
			return
		}
	}
	var refunded string
	outcome, uid, err := h.apply(r.Context(), ev, &refunded)
	if err != nil {
		if h.Log != nil {
			h.Log.Error("stripe webhook: could not apply the event; Stripe will retry", "event", ev.ID, "type", ev.Type, "err", err.Error())
		}
		http.Error(w, "retry", http.StatusInternalServerError)
		return
	}
	if uid != uuid.Nil && h.Invalidate != nil {
		h.Invalidate(uid)
	}
	h.observe(ev.Type, outcome)
	h.cancelRefunded(r.Context(), refunded)
	h.checkCountry(r.Context(), ev, outcome)
	w.WriteHeader(http.StatusOK)
}

// apply records the event and applies it, in one transaction. It returns the outcome and the account whose plan changed (uuid.Nil: none).
func (h *Handler) apply(ctx context.Context, ev Event, refunded *string) (string, uuid.UUID, error) {
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", uuid.Nil, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	res, err := tx.ExecContext(ctx, `INSERT INTO stripe_events (event_id, type) VALUES ($1, $2) ON CONFLICT (event_id) DO NOTHING`, ev.ID, ev.Type)
	if err != nil {
		return "", uuid.Nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return OutcomeDuplicate, uuid.Nil, nil
	}
	var outcome string
	var uid uuid.UUID
	switch ev.Type {
	case "checkout.session.completed":
		outcome, err = h.checkoutCompleted(ctx, tx, ev)
	case "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted":
		outcome, uid, err = h.subscriptionChanged(ctx, tx, ev)
	case "charge.refunded":
		outcome, uid, err = h.chargeRefunded(ctx, tx, ev, refunded)
	default:
		outcome = OutcomeIgnored
	}
	if err != nil {
		return "", uuid.Nil, err
	}
	return outcome, uid, tx.Commit()
}

// checkoutCompleted links the account that started the Checkout (client_reference_id, set by Rivolt) to its Stripe customer. The plan itself
// comes from the subscription events.
func (h *Handler) checkoutCompleted(ctx context.Context, tx *sql.Tx, ev Event) (string, error) {
	var cs CheckoutSession
	if err := json.Unmarshal(ev.Data.Object, &cs); err != nil {
		return "", err
	}
	uid, err := uuid.Parse(cs.ClientReferenceID)
	if cs.Mode != "subscription" || cs.Customer == "" || err != nil {
		return OutcomeIgnored, nil
	}
	ok, err := linkCustomer(ctx, tx, uid, cs.Customer)
	if errors.Is(err, errCustomerOwned) {
		h.warnCustomerOwned(ev)
		return OutcomeIgnored, nil
	}
	if err != nil {
		return "", err
	}
	if !ok {
		return OutcomeUnmapped, nil
	}
	return OutcomeApplied, nil
}

// errCustomerOwned: the Stripe customer is already another account's. Retrying cannot change that, so the event is acknowledged, not 500ed.
var errCustomerOwned = errors.New("stripe: customer belongs to another account")

func (h *Handler) warnCustomerOwned(ev Event) {
	if h.Log != nil {
		h.Log.Warn("stripe webhook: event names a customer that belongs to another account; ignored", "event", ev.ID, "type", ev.Type)
	}
}

// linkCustomer records uid's Stripe customer. false: no such account (a deleted one), nothing recorded.
func linkCustomer(ctx context.Context, tx *sql.Tx, uid uuid.UUID, customer string) (bool, error) {
	// stripe_customer_id is UNIQUE: a customer that is another account's would fail the insert with a violation, a 500 Stripe retries for days.
	var other uuid.UUID
	switch err := tx.QueryRowContext(ctx, `SELECT user_id FROM billing_customers WHERE stripe_customer_id = $1 AND user_id <> $2`, customer, uid).Scan(&other); {
	case err == nil:
		return false, errCustomerOwned
	case !errors.Is(err, sql.ErrNoRows):
		return false, err
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO billing_customers (user_id, stripe_customer_id)
		SELECT id, $2 FROM users WHERE id = $1
		ON CONFLICT (user_id) DO UPDATE SET stripe_customer_id = EXCLUDED.stripe_customer_id, updated_at = now()`, uid, customer)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// accountFor finds the account of a Stripe object: the user id Rivolt put in the subscription's metadata, else the customer on record.
func accountFor(ctx context.Context, tx *sql.Tx, metadata map[string]string, customer string) (uuid.UUID, error) {
	if raw := metadata[MetadataUserID]; raw != "" {
		if uid, err := uuid.Parse(raw); err == nil {
			var ok bool
			if err := tx.QueryRowContext(ctx, `SELECT true FROM users WHERE id = $1`, uid).Scan(&ok); err == nil && ok {
				return uid, nil
			} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return uuid.Nil, err
			}
		}
	}
	if customer == "" {
		return uuid.Nil, nil
	}
	var uid uuid.UUID
	err := tx.QueryRowContext(ctx, `SELECT user_id FROM billing_customers WHERE stripe_customer_id = $1`, customer).Scan(&uid)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, nil
	}
	return uid, err
}

// customerClosed reports whether the Stripe customer belonged to an account that was deleted (stripe_closed_customers).
func customerClosed(ctx context.Context, tx *sql.Tx, customer string) (bool, error) {
	if customer == "" {
		return false, nil
	}
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM stripe_closed_customers WHERE customer_id = $1`, customer).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// subscriptionChanged applies a subscription's state to the account's stripe entitlement.
func (h *Handler) subscriptionChanged(ctx context.Context, tx *sql.Tx, ev Event) (string, uuid.UUID, error) {
	var sub Subscription
	if err := json.Unmarshal(ev.Data.Object, &sub); err != nil {
		return "", uuid.Nil, err
	}
	status, ok := EntitlementStatus(sub.Status)
	if ev.Type == "customer.subscription.deleted" {
		status, ok = entitlements.StatusEnded, true
	}
	end := sub.PeriodEnd()
	if status == entitlements.StatusPastDue {
		// A failed renewal: Stripe has already moved the subscription to the new period, so its end is a month (or a year) after the failure.
		// The grace runs from the instant the paid period ended, which is the new period's start. Every past-due event of the failure carries
		// the same start, so storing it each time is steady; a later success stores the real end again.
		if start := sub.PeriodStart(); !start.IsZero() {
			end = start
		}
	}
	if status == entitlements.StatusEnded && end.IsZero() {
		// An ending is the one fact the event exists to say; without a period end it ends now (the time Stripe stamped it).
		end = time.Unix(ev.Created, 0)
	}
	if sub.ID == "" || !ok || end.IsZero() {
		return OutcomeIgnored, uuid.Nil, nil
	}
	uid, err := accountFor(ctx, tx, sub.Metadata, sub.Customer)
	if err != nil {
		return "", uuid.Nil, err
	}
	if uid == uuid.Nil {
		// The customer of an account that was deleted (its subscriptions were cancelled by the deletion): nothing to apply, and retrying
		// for days would only get the endpoint switched off. Acknowledged.
		if closed, err := customerClosed(ctx, tx, sub.Customer); err != nil {
			return "", uuid.Nil, err
		} else if closed {
			return OutcomeIgnored, uuid.Nil, nil
		}
		// Not acknowledged: the whole delivery (claim included) rolls back and Stripe retries, by which time the checkout event that
		// links the customer has usually been applied. A subscription that is not Rivolt's keeps retrying until Stripe gives up.
		if h.Log != nil {
			h.Log.Warn("stripe webhook: subscription event for no known account yet; Stripe will retry", "event", ev.ID, "subscription", sub.ID)
		}
		outcome, err := h.unmapped(ev)
		return outcome, uuid.Nil, err
	}
	if sub.Customer != "" {
		if _, err := linkCustomer(ctx, tx, uid, sub.Customer); errors.Is(err, errCustomerOwned) {
			h.warnCustomerOwned(ev)
			return OutcomeIgnored, uuid.Nil, nil
		} else if err != nil {
			return "", uuid.Nil, err
		}
	}
	// A full refund ended this account's Pro at revoked_at: nothing older than that may bring it back.
	var revoked sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT revoked_at FROM billing_customers WHERE user_id = $1`, uid).Scan(&revoked); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", uuid.Nil, err
	}
	if revoked.Valid && ev.Created <= revoked.Int64 {
		return OutcomeStale, uuid.Nil, nil
	}
	// Events can arrive out of order: only the newest one per subscription moves the entitlement. Stripe's created has one-second resolution,
	// so on a tie an ending wins: whichever of the two was sent last, a subscription that ended must not come back.
	interval, amount, currency := sub.Terms()
	res, err := tx.ExecContext(ctx, `
		INSERT INTO billing_stripe_subs (subscription_id, user_id, last_event_created, price_interval, unit_amount, currency, trialing)
		VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5::bigint, 0), NULLIF($6, ''), $7)
		ON CONFLICT (subscription_id) DO UPDATE SET last_event_created = EXCLUDED.last_event_created, updated_at = now(),
		    price_interval = COALESCE(EXCLUDED.price_interval, billing_stripe_subs.price_interval),
		    unit_amount    = COALESCE(EXCLUDED.unit_amount, billing_stripe_subs.unit_amount),
		    currency       = COALESCE(EXCLUDED.currency, billing_stripe_subs.currency),
		    trialing       = EXCLUDED.trialing
		 WHERE billing_stripe_subs.last_event_created < EXCLUDED.last_event_created
		    OR (billing_stripe_subs.last_event_created = EXCLUDED.last_event_created AND $8)`,
		sub.ID, uid, ev.Created, interval, amount, currency, sub.Status == "trialing", status == entitlements.StatusEnded)
	if err != nil {
		return "", uuid.Nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return OutcomeStale, uuid.Nil, nil
	}
	// payment_failed is the TRANSITION into past due, once per failure: Stripe sends several subscription.updated events while it retries the
	// invoice, and each would otherwise count. The previous status is read here, in the same transaction as the write below.
	var before sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT status FROM entitlements WHERE user_id = $1 AND source = 'stripe'`, uid).Scan(&before); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", uuid.Nil, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO entitlements (user_id, source, status, current_period_end, external_id, cancel_at_period_end)
		VALUES ($1, 'stripe', $2, $3, $4, $5)
		ON CONFLICT (user_id, source) DO UPDATE SET status = EXCLUDED.status, current_period_end = EXCLUDED.current_period_end,
		    external_id = EXCLUDED.external_id, cancel_at_period_end = EXCLUDED.cancel_at_period_end,
		    updated_at = CASE WHEN entitlements.status = 'ended' AND EXCLUDED.status = 'ended' THEN entitlements.updated_at ELSE now() END,
		    grace_cancel_queued_at = CASE WHEN EXCLUDED.status = 'past_due' THEN entitlements.grace_cancel_queued_at END`,
		uid, status, end, sub.ID, sub.WillCancel() && status == entitlements.StatusActive); err != nil {
		return "", uuid.Nil, err
	}
	if status == entitlements.StatusPastDue && before.String != entitlements.StatusPastDue && ev.Type != "customer.subscription.deleted" && h.OnBilling != nil {
		h.OnBilling("payment_failed")
	}
	return OutcomeApplied, uid, nil
}

// chargeRefunded ends the account's Stripe Pro after a full refund (a refund of the whole charge: Pro is not kept on a returned payment) and
// queues the cancellation of the customer's Stripe subscriptions in the same transaction, so a refunded customer is never charged again. The
// cancel itself runs right after the commit (cancelRefunded), or from the retry queue (stripe_cancel_retrier) when Stripe cannot be reached.
// A partial refund changes nothing. *refunded is set to the customer whose subscriptions are to be cancelled.
func (h *Handler) chargeRefunded(ctx context.Context, tx *sql.Tx, ev Event, refunded *string) (string, uuid.UUID, error) {
	var ch Charge
	if err := json.Unmarshal(ev.Data.Object, &ch); err != nil {
		return "", uuid.Nil, err
	}
	if !ch.Refunded || ch.Customer == "" {
		return OutcomeIgnored, uuid.Nil, nil
	}
	uid, err := accountFor(ctx, tx, nil, ch.Customer)
	if err != nil {
		return "", uuid.Nil, err
	}
	if uid == uuid.Nil {
		if closed, err := customerClosed(ctx, tx, ch.Customer); err != nil {
			return "", uuid.Nil, err
		} else if closed {
			return OutcomeIgnored, uuid.Nil, nil
		}
		outcome, err := h.unmapped(ev)
		return outcome, uuid.Nil, err
	}
	if err := endProForRefund(ctx, tx, uid, ch.Customer, ev.Created); err != nil {
		return "", uuid.Nil, err
	}
	// A refund of the charge the account's self-serve refund reserved (a lost answer, or a Dashboard refund) spends that refund.
	if _, err := tx.ExecContext(ctx, `UPDATE billing_self_refunds SET state = 'done', done_at = now() WHERE user_id = $1 AND charge_id = $2 AND state = 'pending'`, uid, ch.ID); err != nil {
		return "", uuid.Nil, err
	}
	*refunded = ch.Customer
	return OutcomeApplied, uid, nil
}

// endProForRefund ends an account's Stripe Pro after a full refund and queues the cancellation of its Stripe subscriptions, in the caller's
// transaction. at is the event time (unix seconds) after which nothing older may bring Pro back. Repeatable: the webhook for a self-serve
// refund runs it again after the refund flow already did, and changes nothing.
func endProForRefund(ctx context.Context, tx *sql.Tx, uid uuid.UUID, customer string, at int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE billing_customers SET revoked_at = GREATEST(COALESCE(revoked_at, 0), $2), updated_at = now() WHERE user_id = $1`, uid, at); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE entitlements SET status = 'ended', cancel_at_period_end = FALSE,
		       updated_at = CASE WHEN status = 'ended' THEN updated_at ELSE now() END
		 WHERE user_id = $1 AND source = 'stripe'`, uid); err != nil {
		return err
	}
	return db.EnqueueStripeRefundCancel(ctx, tx, customer)
}

// cancelRefunded cancels a refunded customer's subscriptions now (immediately, no proration, no invoice) and clears the queued cancel. Already
// cancelled subscriptions are skipped, so a repeat or a manual cancel is harmless. A failure is logged and left to the retrier.
// The webhook answers only after this returns, so a slow Stripe holds the response for up to the 10 s timeout below; Stripe retries a late
// answer, and the event is already recorded, so the repeat is a no-op.
func (h *Handler) cancelRefunded(ctx context.Context, customer string) {
	if customer == "" || h.Canceller == nil {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := h.Canceller.CancelCustomerSubscriptions(cctx, customer); err != nil {
		if h.Log != nil {
			h.Log.Warn("stripe webhook: cancelling a refunded customer's subscription failed; queued for retry", "err", queueText(err))
		}
		return
	}
	if err := db.ResolveStripeRefundCancel(cctx, h.DB, customer); err != nil && h.Log != nil {
		h.Log.Warn("stripe webhook: clearing the queued cancel failed", "err", err.Error())
	}
}

// checkCountry is the US-only guard: Rivolt Pro is sold in the United States only. After an event has been applied it looks at the billing
// country: on checkout.session.completed the one the customer entered at Checkout, on customer.subscription.updated the customer's address,
// read from Stripe. An address changed later in the Portal emits customer.updated, which is not subscribed to, so that change is caught at
// the next subscription change (a plan change, or the renewal at the latest). A country other than the US is reported (a WARN with the
// country code and the opaque Stripe customer id, never the address or any name or email, and OnNonUS for the counter) and NOTHING else: the account keeps the Pro it paid for, because refusing
// silently is worse; the operator refunds in full, cancels and writes to the customer (docs/launch-flip.md in rivolt-infra). Best effort: a
// failure to read the country is not the event's failure.
func (h *Handler) checkCountry(ctx context.Context, ev Event, outcome string) {
	if outcome != OutcomeApplied {
		return
	}
	var customer, country string
	switch ev.Type {
	case "checkout.session.completed":
		var cs CheckoutSession
		if json.Unmarshal(ev.Data.Object, &cs) != nil {
			return
		}
		customer, country = cs.Customer, strings.ToUpper(strings.TrimSpace(cs.CustomerDetails.Address.Country))
	case "customer.subscription.updated":
		var sub Subscription
		if json.Unmarshal(ev.Data.Object, &sub) != nil || sub.Customer == "" || h.Countries == nil {
			return
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		c, err := h.Countries.CustomerCountry(cctx, sub.Customer)
		if err != nil {
			return
		}
		customer, country = sub.Customer, c
	default:
		return
	}
	if country == "" || country == "US" {
		return
	}
	key := customer + "/" + country
	if _, dup := h.seen.LoadOrStore(key, true); dup {
		return
	}
	if h.OnNonUS != nil {
		h.OnNonUS(country)
	}
	if h.Log != nil {
		// The customer id is an opaque Stripe id (no name, email or address): the operator finds the customer by it, since Stripe's search
		// does not filter by address country.
		h.Log.Warn("stripe webhook: a billing address outside the US; the account keeps Pro, the operator refunds and cancels", "country", country, "customer", customer, "event_type", ev.Type)
	}
}
