package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// StripeCancelItem is a queued Stripe cancellation: the customer whose subscriptions must be cancelled.
type StripeCancelItem struct {
	ID       uuid.UUID
	Customer string
	Attempts int
	// Refund: the subscriptions are cancelled after a full refund; the account and the Stripe customer stay (an account deletion also deletes the customer).
	Refund bool
	// GraceSub: a grace-end cancel (not Refund): only this subscription, and only while Stripe still reports it past_due or unpaid. A customer's
	// other subscriptions (a new one made after the grace) are never touched.
	GraceSub string
}

func stripeQueueKey(customer string) string { return "stripe:" + customer }

// refundMarker starts the error text of a queued refund cancel: the row has the account-deletion row's key (the table's check allows no other
// stripe key), and the marker says its customer is only to have its subscriptions cancelled, not deleted. A customer remembered as closed (its
// account was deleted since) is a deletion again.
const refundMarker = "refund:"

// EnqueueStripeRefundCancel queues, in the caller's transaction, the cancellation of a refunded customer's subscriptions. The row is due at once
// (the retrier's next pass), so the cancel does not wait out the first backoff; an already queued customer is left as it is.
func EnqueueStripeRefundCancel(ctx context.Context, tx *sql.Tx, customer string) error {
	if !strings.HasPrefix(customer, "cus_") {
		return errors.New("db: stripe cancel queue needs a Stripe customer id")
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO idp_delete_failures (username, error, kind, last_tried)
		VALUES ($1, $2, 'stripe', NOW() - interval '1 hour')
		ON CONFLICT (lower(username)) DO NOTHING`, stripeQueueKey(customer), refundMarker+" cancel queued")
	return err
}

const graceMarker = "grace:"

// enqueueStripeGraceCancel queues, in the caller's transaction, the cancel of one past-due subscription (the marker carries its id). A customer
// already queued (a refund or a deletion) is left as it is: that cancel covers it.
func enqueueStripeGraceCancel(ctx context.Context, tx *sql.Tx, customer, sub string) error {
	if !strings.HasPrefix(customer, "cus_") || !strings.HasPrefix(sub, "sub_") || strings.ContainsAny(sub, " :") {
		return errors.New("db: stripe grace cancel needs a Stripe customer and subscription id")
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO idp_delete_failures (username, error, kind, last_tried)
		VALUES ($1, $2, 'stripe', NOW() - interval '1 hour')
		ON CONFLICT (lower(username)) DO NOTHING`, stripeQueueKey(customer), graceMarker+sub+" grace ended, cancel queued")
	return err
}

// QueueGraceEndCancels queues, once, the Stripe cancel of every paid subscription whose renewal failed and whose grace (grace after its period
// end) has run out, so Stripe's own payment retries cannot charge a person whose Pro has ended. It reuses the refund cancel (subscriptions
// only; the account and the Stripe customer stay). Each row is marked in the transaction that queues it, and rows are taken with SKIP LOCKED,
// so a repeated pass or a second replica never queues one twice. A row that went back to active (a payment inside the grace) is never taken.
// It returns how many were queued.
func QueueGraceEndCancels(ctx context.Context, d *sql.DB, grace time.Duration, limit int) (int, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck
	rows, err := tx.QueryContext(ctx, `
		SELECT e.user_id, c.stripe_customer_id, e.external_id
		  FROM entitlements e
		  JOIN billing_customers c ON c.user_id = e.user_id
		 WHERE e.source = 'stripe' AND e.status = 'past_due' AND e.current_period_end IS NOT NULL
		   AND e.current_period_end + make_interval(secs => $1) <= now()
		   AND e.grace_cancel_queued_at IS NULL
		   AND c.stripe_customer_id LIKE 'cus\_%' AND e.external_id LIKE 'sub\_%'
		 ORDER BY e.current_period_end
		 LIMIT $2
		   FOR UPDATE OF e SKIP LOCKED`, grace.Seconds(), limit)
	if err != nil {
		return 0, err
	}
	type due struct {
		user     uuid.UUID
		customer string
		sub      string
	}
	var list []due
	for rows.Next() {
		var x due
		if err := rows.Scan(&x.user, &x.customer, &x.sub); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, x := range list {
		if err := enqueueStripeGraceCancel(ctx, tx, x.customer, x.sub); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE entitlements SET grace_cancel_queued_at = now() WHERE user_id = $1 AND source = 'stripe'`, x.user); err != nil {
			return 0, err
		}
	}
	return len(list), tx.Commit()
}

// ResolveStripeRefundCancel removes a customer's queued refund cancellation once it has been done.
func ResolveStripeRefundCancel(ctx context.Context, d *sql.DB, customer string) error {
	_, err := d.ExecContext(ctx, `DELETE FROM idp_delete_failures WHERE kind = 'stripe' AND username = $1 AND error LIKE $2`, stripeQueueKey(customer), refundMarker+"%")
	return err
}

// RecordStripeCancelFailure queues (or, for a customer already queued, counts another failed attempt of) the cancellation of a deleted
// account's Stripe subscriptions. errMsg must not contain a key. The row names the Stripe customer only.
func RecordStripeCancelFailure(ctx context.Context, d *sql.DB, customer, errMsg string) (uuid.UUID, error) {
	if d == nil || !strings.HasPrefix(customer, "cus_") {
		return uuid.Nil, errors.New("db: stripe cancel queue needs a database and a Stripe customer id")
	}
	var id uuid.UUID
	err := d.QueryRowContext(ctx, `
		INSERT INTO idp_delete_failures (username, error, kind)
		VALUES ($1, $2, 'stripe')
		ON CONFLICT (lower(username)) DO UPDATE
		   SET error = EXCLUDED.error,
		       attempts = idp_delete_failures.attempts + 1,
		       last_tried = NOW()
		RETURNING id`, stripeQueueKey(customer), errMsg).Scan(&id)
	return id, err
}

// ClaimDueStripeCancels returns up to limit queued cancellations whose backoff has elapsed (5 min doubling per attempt, capped at ONE HOUR:
// a subscription still billing a deleted person is not something to wait a day on) and stamps them as tried now, so another replica skips
// them.
func ClaimDueStripeCancels(ctx context.Context, d *sql.DB, limit int) ([]StripeCancelItem, error) {
	rows, err := d.QueryContext(ctx, `
		UPDATE idp_delete_failures f SET last_tried = NOW()
		 WHERE f.id IN (
		     SELECT id FROM idp_delete_failures
		      WHERE kind = 'stripe'
		        AND last_tried <= NOW() - LEAST(interval '5 minutes' * power(2, LEAST(GREATEST(attempts - 1, 0), 9)), interval '1 hour')
		      ORDER BY last_tried
		      LIMIT $1
		      FOR UPDATE SKIP LOCKED)
		 RETURNING f.id, f.username, f.attempts,
		           f.error LIKE 'refund:%' AND NOT EXISTS (SELECT 1 FROM stripe_closed_customers c WHERE c.customer_id = substr(f.username, 8)),
		           CASE WHEN f.error LIKE 'grace:%' THEN split_part(substr(f.error, 7), ' ', 1) ELSE '' END`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StripeCancelItem
	for rows.Next() {
		var it StripeCancelItem
		var key string
		if err := rows.Scan(&it.ID, &key, &it.Attempts, &it.Refund, &it.GraceSub); err != nil {
			return nil, err
		}
		it.Customer = strings.TrimPrefix(key, "stripe:")
		out = append(out, it)
	}
	return out, rows.Err()
}

// StripeCancelFailedAgain counts another failed attempt for a queued cancellation.
func StripeCancelFailedAgain(ctx context.Context, d *sql.DB, id uuid.UUID, errMsg string) error {
	_, err := d.ExecContext(ctx, `
		UPDATE idp_delete_failures SET attempts = attempts + 1, last_tried = NOW(),
		       error = CASE WHEN error LIKE 'refund:%' THEN 'refund: ' || $2
		                    WHEN error LIKE 'grace:%' THEN split_part(error, ' ', 1) || ' ' || $2 ELSE $2 END
		 WHERE id = $1 AND kind = 'stripe'`, id, errMsg)
	return err
}

// StripeCancelBacklog is how many cancellations are still queued and how long the oldest has waited: what the alert watches.
func StripeCancelBacklog(ctx context.Context, d *sql.DB) (pending int, oldest time.Duration, err error) {
	var secs sql.NullFloat64
	err = d.QueryRowContext(ctx, `
		SELECT count(*), EXTRACT(EPOCH FROM now() - min(failed_at)) FROM idp_delete_failures WHERE kind = 'stripe'`).Scan(&pending, &secs)
	if secs.Valid {
		oldest = time.Duration(secs.Float64 * float64(time.Second))
	}
	return pending, oldest, err
}

// MarkStripeCustomerClosed remembers that the customer belonged to a deleted account (so its leftover events are acknowledged).
func MarkStripeCustomerClosed(ctx context.Context, d *sql.DB, customer string) error {
	_, err := d.ExecContext(ctx, `INSERT INTO stripe_closed_customers (customer_id) VALUES ($1) ON CONFLICT (customer_id) DO NOTHING`, customer)
	return err
}

// PurgeClosedStripeCustomers drops tombstones older than 30 days (Stripe stops retrying a failed event after about three).
func PurgeClosedStripeCustomers(ctx context.Context, d *sql.DB) (int64, error) {
	res, err := d.ExecContext(ctx, `DELETE FROM stripe_closed_customers WHERE closed_at < now() - interval '30 days'`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
