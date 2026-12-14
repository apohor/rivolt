// Pro screen wording, from growth's docs/PRO_LAUNCH_COPY.md section 10 (PR #1366; DA's copy check is part of that PR, so until it
// lands this is LAUNCH-BLOCKING to re-verify against the merged text). Prices are the plan's. The iPhone twin is ProCopy in
// ios/Rivolt/Views/ProPaywall.swift.

import { daysLeft, planDate, type GraceFrom, type PlanState } from "./plan";

export type Interval = "month" | "year";

// How far back the free window reaches, in words: the number is the server's (history_months of /api/auth/me; 6, or 12 for an account still
// inside the 30 days' notice of the change), never written here. Without it (an older server) nothing is claimed about the length.
export function windowWords(months?: number | null): string {
  return typeof months === "number" && months > 0 ? `the last ${months} months` : "only recent months";
}

// The Pro sheet's list: the history line names the window of this account's own free tier.
export function proIncluded(months?: number | null): string[] {
  return [`Unlimited history and trends (free tier: ${windowWords(months)})`, ...PRO.included];
}

// The Pro-only model (trial, grace, paused): recording itself is Pro, so the sheet says so and never calls recording free or names a
// free tier these accounts do not have. A grandfathered free account keeps PRO.included. Twin of the iPhone's ProCopy.includedProOnly.
export const PRO_ONLY = {
  subtitle: "Keep recording your truck, with full history and trip planning, from $3.99 a month.",
  included: [
    "Recording your truck: every drive and charge, and every alert",
    "Unlimited history and trends",
    "Range near a temperature",
    "Trip planning, including multi-day plans and overnight stops",
    "Rain or snow likely at your stops on arrival (contiguous US, NOAA RRFS forecast radar)",
    "Re-plan from where the truck is, and plan-vs-actual after the trip",
    "Unlimited saved trips",
    "Every vehicle shown",
    "iPhone: every widget and the charging Live Activity",
    "Always free: the demo truck, the full export of what was recorded, and deletion",
  ],
};

export const PRO = {
  title: "Rivolt Pro",
  subtitle: "Full history, multi-day trips and more widgets, from $3.99 a month.",
  included: [
    "Range near a temperature",
    "Multi-day trip plans with hotel and campground overnights",
    "Rain or snow likely at your stops on arrival (contiguous US, NOAA RRFS forecast radar; free: a note when stops are wet)",
    "Re-plan from where the truck is, and plan-vs-actual after the trip",
    "Unlimited saved trips (free: 3)",
    "Every vehicle shown (free: 1)",
    "iPhone: every widget except the small Now widget (the charging Live Activity is free)",
    "Always free, on every plan: recording, every alert, imports, share cards, trip share links, the charging Live Activity, the small Now widget, the full export, deletion",
  ],
  // Nothing is pre-selected.
  options: {
    year: { label: "Yearly", price: "$34.99", unit: "a year", extra: "about $2.92 a month", renews: "yearly" },
    month: { label: "Monthly", price: "$3.99", unit: "a month", extra: "", renews: "monthly" },
  },
  underButton: "Payment through Stripe. Rivolt never sees your card. Stop paying and nothing is deleted.",
  // Stripe Checkout is US-only at launch (DA E1). Web only: the iPhone sheet leaves territories to Apple.
  usBilling: "Web purchases need a US billing address for now.",
  manageStripe: "Manage subscription",
  manageStripeHelp: "Opens Stripe's portal, where you change the plan, update the card or cancel in one step. Cancelling keeps Pro until the paid period ends.",
  manageApple: "Opens your Apple subscriptions, where you change or cancel the plan. Cancelling keeps Pro until the paid period ends. On your iPhone: Settings → your name → Subscriptions.",
  notAffiliated: "Not affiliated with Rivian.",
  billingUnavailable: "Billing isn't available yet. Nothing was charged.",
} as const;

// Self-serve refund (web Pro, within 14 days of a payment, once per account). Facts only; no promises about when the bank shows it.
export function money(cents: number, currency: string): string {
  try {
    return new Intl.NumberFormat("en-US", { style: "currency", currency: currency.toUpperCase() }).format(cents / 100);
  } catch {
    return `${(cents / 100).toFixed(2)} ${currency.toUpperCase()}`;
  }
}
// model: the server runs the Pro-only model (it sends plan_phase). The card cannot tell the two groups apart, so the line is true for both:
// an account that has the free tier goes back to it, any other one gets the 7-day grace and then recording pauses (the Terms, "If Pro ends").
const AFTER_REFUND = "If your account has the free tier, it goes back to it; otherwise recording continues for 7 days, then pauses.";
export const REFUND = {
  action: "Refund and cancel",
  offer: (amount: string, until: string, model = false) =>
    model
      ? `You can refund your latest payment of ${amount} until ${until}. Your subscription ends right away. ${AFTER_REFUND} Nothing is deleted.`
      : `You can refund your latest payment of ${amount} until ${until}. Pro ends right away and the account goes back to the free tier. Nothing is deleted.`,
  confirm: (amount: string, model = false) =>
    model ? `Refund ${amount} and end your subscription now? This can be done once per account.` : `Refund ${amount} and end Pro now? This can be done once per account.`,
  yes: "Yes, refund and cancel",
  keep: "Keep Pro",
  done: (amount: string, model = false) =>
    model
      ? `Refunded ${amount} to your payment method. Your subscription has ended. ${AFTER_REFUND} Nothing was deleted.`
      : `Refunded ${amount} to your payment method. Pro has ended and the account is on the free tier. Nothing was deleted.`,
  gone: "A refund is no longer available for this account.",
  failed: "We couldn't refund right now. Try again, or email support@rivolt.dev.",
} as const;

export function checkoutLabel(i: Interval): string {
  const o = PRO.options[i === "year" ? "year" : "month"];
  return `Subscribe: ${o.price} ${o.unit}, renews ${o.renews}`;
}

// Where the first charge happens, for the consent line: "today", except for an account inside free Pro (the founding year, or a grant
// from the operator) subscribing early, whose billing starts when the free period ends (the lead's decision, so no free day is lost). TODO(Pro 7): take this from the actual Stripe Checkout
// session ("on {period_end}" when the session carries a billing start, "today" otherwise) instead of the account's founding end.
export function firstCharge(state: PlanState): string {
  if (state.kind === "pro" && (state.source === "founding" || state.source === "grant")) {
    const d = planDate(state.periodEnd);
    if (d) return `on ${d}`;
  }
  // Stripe starts billing when the trial ends, so subscribing early costs nothing extra (the card is charged on that date).
  if (state.kind === "trial") {
    const d = planDate(state.endsDay ?? state.endsOn);
    if (d) return `on ${d}`;
  }
  return "today";
}

// The renewal sentence for the choice, directly above the button next to an unticked box (compliance B1/B2).
export function consentText(i: Interval, state: PlanState): string {
  const o = PRO.options[i === "year" ? "year" : "month"];
  return `I understand that Rivolt Pro renews automatically at ${o.price} ${o.unit} until I cancel, that the first charge is ${firstCharge(state)}, and that I can cancel in one step from Settings → Account → Plan. 14-day refund on any payment, no questions.`;
}

// The Settings plan card, one state at a time: [title, line, action | null].
export function planCardCopy(state: PlanState): { title: string; line: string; action: string | null } | null {
  switch (state.kind) {
    case "off":
      return null;
    case "free":
      return { title: "Free", line: `Recording, alerts, ${windowWords(state.months)} and the full export, always.`, action: "See Pro" };
    case "pro":
      // A failed payment comes first: it is the one that needs the person to do something (web only: Apple handles its own).
      if (state.graceEnds && state.source === "stripe")
        return { title: "Rivolt Pro, payment failed", line: `Update your card by ${planDate(state.graceEnds) || "the end of the week"} to keep Pro. Nothing is deleted either way.`, action: "Update card" };
      // A subscription set to not renew must not say it renews.
      if (state.cancelsAt && (state.source === "stripe" || state.source === "apple"))
        return {
          title: `Rivolt Pro until ${planDate(state.cancelsAt) || planDate(state.periodEnd) || "the end of the period"}`,
          line: "Cancelled; Pro stays on until then. Nothing is deleted after.",
          action: state.source === "stripe" ? "Resubscribe" : "Manage subscription",
        };
      if (state.source === "apple") return { title: `Rivolt Pro${state.periodEnd ? `, renews ${planDate(state.periodEnd)}` : ""}`, line: "Billed through Apple.", action: "Manage subscription" };
      if (state.source === "stripe") return { title: `Rivolt Pro${state.periodEnd ? `, renews ${planDate(state.periodEnd)}` : ""}`, line: "Billed through Stripe.", action: "Manage subscription" };
      if (state.source === "founding")
        return {
          title: `Rivolt Pro, free until ${planDate(state.periodEnd) || "the end of the year"}`,
          line: "Yours at no charge for the first year; no card, nothing is charged. We'll email you at least 30 days before it ends.",
          action: "See what free keeps",
        };
      // A grant from the operator: free until its date, and no email comes before it ends (the founding line's promise is not made here).
      if (state.periodEnd && planDate(state.periodEnd))
        return { title: `Rivolt Pro, free until ${planDate(state.periodEnd)}`, line: "Yours at no charge until then; no card, nothing is charged. Nothing is deleted when it ends.", action: null };
      return { title: "Rivolt Pro", line: "Granted to this account.", action: null };
    case "trial": {
      const n = trialDays(state, new Date());
      if (state.endsOn === null)
        return { title: "Rivolt Pro trial", line: "Your 30 days start when you connect your Rivian vehicle. No card is needed and nothing is charged.", action: null };
      return {
        title: n === 0 ? "Rivolt Pro trial: ends today" : `Rivolt Pro trial: ${n === 1 ? "1 day" : `${n ?? 0} days`} left`,
        line: `No card needed; nothing is charged. The trial ends ${planDate(state.endsDay ?? state.endsOn) || "soon"}. Subscribe any time to keep recording; on the web, subscribing now bills you only when the trial ends.`,
        action: "See Pro",
      };
    }
    case "grace":
      return {
        title: graceTitle(state.from),
        line: `Recording stops on ${planDate(state.endsOn) || "the end of the week"} unless you subscribe. Nothing is deleted either way.`,
        action: "Subscribe",
      };
    case "paused":
      return {
        title: "Recording is paused",
        line: "Your history is kept. Subscribe and recording resumes and everything shows again. Time while paused is not backfilled. Export and deletion stay free (Settings → Data).",
        action: "Subscribe",
      };
    case "lapsed":
      return {
        title: `Your Pro ended${planDate(state.endedOn) ? ` on ${planDate(state.endedOn)}` : ""}`,
        line: `Showing ${windowWords(state.months)}. Nothing is deleted; older history stays stored and is in your export any time (Settings → Data).`,
        // Pro has already ended here, so "Keep Pro" is wrong (it reads as cancelling an end that happened): the same label the free card uses.
        action: "See Pro",
      };
  }
}

function graceTitle(from: GraceFrom): string {
  return from === "founding" ? "Your free year has ended" : from === "grant" ? "Your Pro has ended" : from === "paid" ? "Your subscription has ended" : "Your trial has ended";
}

// Calendar days (UTC dates, as shown) from now to the trial's last day: 0 on the day it ends. The countdown is by date so the banner agrees with the date shown.
function trialDays(state: Extract<PlanState, { kind: "trial" }>, now: Date): number | null {
  if (!state.endsDay) return daysLeft(state.endsOn, now);
  const end = Date.parse(`${state.endsDay}T00:00:00Z`);
  const today = Date.parse(`${now.toISOString().slice(0, 10)}T00:00:00Z`);
  return Number.isFinite(end) ? Math.max(0, Math.round((end - today) / 86_400_000)) : null;
}

// The Pro-only model's banners (docs/PRO_ONLY_MODEL.md section 5). null: no banner for this state.
// Trial: only in the last 7 days. Grace and paused: always, not dismissible.
export function trialBanner(state: PlanState, now: Date = new Date()): string | null {
  if (state.kind !== "trial" || state.endsOn === null) return null;
  const n = trialDays(state, now);
  if (n === null || n > 7) return null;
  return `Your Pro trial ends ${n === 0 ? "today" : `in ${n === 1 ? "1 day" : `${n} days`}`}. Subscribe to keep recording your truck.`;
}

export function trialGraceBanner(state: PlanState): string | null {
  if (state.kind !== "grace") return null;
  const when = planDate(state.endsOn);
  return `${graceTitle(state.from)}. Recording stops${when ? ` on ${when}` : " at the end of the week"} unless you subscribe. Nothing is deleted.`;
}

export function pausedBanner(state: PlanState): string | null {
  if (state.kind !== "paused") return null;
  return "Recording is paused. Your history is kept; subscribe and recording resumes and everything shows again.";
}

// The payment-failed banner (7-day grace, web only): shown while Stripe is retrying; nothing is deleted either way.
export function graceBanner(state: PlanState): string | null {
  if (state.kind !== "pro" || state.source !== "stripe" || !state.graceEnds) return null;
  return `A payment for Rivolt Pro failed. Update your card in Settings → Account → Plan by ${planDate(state.graceEnds) || "the end of the week"} to keep Pro. Either way, nothing is deleted.`;
}

// The lapse banner (dismissable, on Now and in Settings).
export function lapseBanner(state: PlanState): string {
  const on = state.kind === "lapsed" ? planDate(state.endedOn) : "";
  return `Your Pro ended${on ? ` on ${on}` : ""}. Showing ${windowWords(state.kind === "lapsed" ? state.months : undefined)}. Nothing is deleted; older history stays stored and is in your export any time (Settings → Data).`;
}

// Shown in the delete-account flow of an account paying through the App Store: the server cannot cancel an Apple subscription, so the
// person must (the iPhone's delete sheet says the same).
export const DELETE_APPLE_NOTE = "Cancel your App Store subscription first in iPhone Settings → Subscriptions; deleting your Rivolt account doesn't cancel it.";
