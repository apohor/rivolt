// The plan an account is on, for the paywall, the Settings card and the lapse notice, from the plan fields of GET /api/auth/me.
// Billing off (a self-hosted server, `billing_enabled` false or absent), the demo account, or a failed entitlement lookup all mean
// "off": no plan screen of any kind.

import type { AuthUser } from "./api";

export type PlanFields = Pick<
  AuthUser,
  | "plan"
  | "plan_source"
  | "plan_period_end"
  | "plan_trial_ends"
  | "plan_cancels_at"
  | "plan_grace_ends"
  | "plan_ended_at"
  | "plan_ended_source"
  | "plan_date_basis"
  | "plan_period_end_date"
  | "plan_trial_ends_date"
  | "plan_cancels_date"
  | "plan_grace_ends_date"
  | "plan_ended_date"
  | "plan_phase"
  | "plan_trial_grace_ends"
  | "recording_paused"
  | "billing_enabled"
  | "history_days"
  | "history_months"
>;

// B8: one billing instant must show one date everywhere. Stripe (and the founding year) show the UTC calendar date of the instant, so with the
// "utc_date" basis the server sends that date ("YYYY-MM-DD") and it is shown as that date, never converted to the reader's zone; Apple's date is the
// device's own, so with the "instant" basis the instant is formatted here. The state carries whichever of the two is to be shown.
function shown(me: PlanFields, instant: string | null | undefined, date: string | null | undefined): string | null {
  return me.plan_date_basis === "utc_date" && date ? date : (instant ?? null);
}

// The calendar date (UTC) of an instant, as the server shows dates (billingdates.UTCDate): a reader in a US zone must not see the day before.
function utcDay(iso: string | null | undefined): string | null {
  const t = iso ? new Date(iso) : null;
  return t && Number.isFinite(t.getTime()) ? t.toISOString().slice(0, 10) : null;
}

// What ended before a grace: the trial, the founding year, a grant, or a subscription (stripe or apple: "paid").
export type GraceFrom = "trial" | "founding" | "grant" | "paid";

export type PlanState =
  | { kind: "off" } // billing is off: everything is on, nothing mentions a plan
  | { kind: "free"; months?: number } // never had Pro; months: how far back the free window reaches, from the server (absent: unknown)
  // cancelsAt: set to not renew, Pro stays on until then. graceEnds: a renewal payment failed, Pro stays on until then (7 days).
  | { kind: "pro"; source: "apple" | "stripe" | "founding" | "grant"; periodEnd: string | null; cancelsAt?: string | null; graceEnds?: string | null }
  | { kind: "lapsed"; endedOn: string | null; endedSource: string | null; months?: number } // had Pro or a trial, now on the free window
  // The Pro-only model (docs/PRO_ONLY_MODEL.md). trial: endsOn null means the 30 days have not started (they start when the first truck is
  // connected). grace: the trial, the founding year, a grant or a subscription ("paid": stripe or apple) ended; Pro stays on until endsOn,
  // then recording pauses. paused: nothing is recorded until the account subscribes; the demo views and the paywall are shown. A grandfathered
  // free account is "free" as before.
  | { kind: "trial"; endsOn: string | null; endsDay?: string | null } // endsOn: the instant (countdown); endsDay: its UTC date (shown)
  | { kind: "grace"; endsOn: string | null; from: GraceFrom }
  | { kind: "paused"; endedOn: string | null };

// Whether the account has Pro features on today: a paid or granted plan, a trial, or the grace after one. Paused and free accounts do not.
export function hasPro(state: PlanState): boolean {
  return state.kind === "pro" || state.kind === "trial" || state.kind === "grace";
}

const DAY = 86_400_000;

export function planState(me: PlanFields | null | undefined): PlanState {
  if (!me || me.plan === undefined || me.billing_enabled !== true) return { kind: "off" };
  if (me.plan_source === "demo" || me.plan_source === "billing_off") return { kind: "off" };
  // The Pro-only model, when the server runs it: plan_phase names the phase, and the three phases below are shown as their own states.
  if (me.plan_phase === "trial") return { kind: "trial", endsOn: me.plan_trial_ends ?? null, endsDay: utcDay(me.plan_trial_ends) };
  if (me.plan_phase === "grace") {
    const s = me.plan_source;
    const from: GraceFrom = s === "founding" || s === "grant" ? s : s === "stripe" || s === "apple" ? "paid" : "trial";
    return { kind: "grace", endsOn: utcDay(me.plan_trial_grace_ends), from };
  }
  if (me.plan_phase === "paused" || me.recording_paused === true) return { kind: "paused", endedOn: shown(me, me.plan_ended_at, me.plan_ended_date) };
  if (me.plan === "pro") {
    // No new account gets a trial (owner decision). An old trial row, if one is still stored, reads as Pro granted to the account.
    const s = me.plan_source;
    const source = s === "apple" || s === "stripe" || s === "founding" || s === "grant" ? s : "grant";
    return {
      kind: "pro",
      source,
      periodEnd: shown(me, me.plan_period_end, me.plan_period_end_date),
      cancelsAt: shown(me, me.plan_cancels_at, me.plan_cancels_date),
      graceEnds: shown(me, me.plan_grace_ends, me.plan_grace_ends_date),
    };
  }
  const months = typeof me.history_months === "number" ? me.history_months : undefined;
  if (me.plan_ended_at) return { kind: "lapsed", endedOn: shown(me, me.plan_ended_at, me.plan_ended_date), endedSource: me.plan_ended_source ?? null, months };
  return { kind: "free", months };
}

// "March 4, 2027" in the reader's language; "" when the value is not a date. A bare calendar date ("2027-03-04", the server's UTC date) is shown as
// that date in any zone; an instant is shown in the reader's zone.
export function planDate(iso: string | null | undefined): string {
  if (!iso) return "";
  const bare = /^\d{4}-\d{2}-\d{2}$/.test(iso);
  const t = new Date(bare ? `${iso}T00:00:00Z` : iso);
  return Number.isFinite(t.getTime()) ? t.toLocaleDateString(undefined, { year: "numeric", month: "long", day: "numeric", ...(bare ? { timeZone: "UTC" } : {}) }) : "";
}

// Whole days left until an instant (never negative), for "3 days left".
export function daysLeft(iso: string | null | undefined, now: Date = new Date()): number | null {
  const t = iso ? new Date(iso).getTime() : NaN;
  return Number.isFinite(t) ? Math.max(0, Math.ceil((t - now.getTime()) / DAY)) : null;
}
