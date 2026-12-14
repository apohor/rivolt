import { useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { Link } from "react-router-dom";
import { backend } from "../lib/api";
import { DemoLinks } from "./DemoLinks";
import { DEMO_HISTORY, DEMO_PLANNER, DEMO_TRENDS } from "../lib/demoLinks";
import { PRO, PRO_ONLY, checkoutLabel, consentText, proIncluded, type Interval } from "../lib/proCopy";
import type { ProFrom } from "../lib/proFrom";
import { planDate, type PlanState } from "../lib/plan";

const ring = "focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-300";
const btn = `rounded-md border border-neutral-700 px-3 py-1.5 text-sm text-neutral-200 hover:border-neutral-500 disabled:opacity-50 ${ring}`;
const solid = `rounded-md bg-emerald-600 px-4 py-2 text-sm font-medium text-white hover:bg-emerald-500 disabled:cursor-not-allowed disabled:opacity-50 ${ring}`;

// What the sheet's Tab key can reach: links, enabled buttons and inputs, a group of radios as one stop (the checked one, else the first), and
// not the two focus sentinels.
function tabStops(box: HTMLElement): HTMLElement[] {
  return [...box.querySelectorAll<HTMLElement>("a[href], button:not([disabled]), input:not([disabled]), [tabindex]:not([tabindex='-1']):not([data-trap])")]
    .filter((el) => el.offsetParent !== null || el === document.activeElement)
    .filter((el) => {
      if (!(el instanceof HTMLInputElement) || el.type !== "radio") return true;
      const group = [...box.querySelectorAll<HTMLInputElement>(`input[type=radio][name="${el.name}"]`)];
      return el === (group.find((r) => r.checked) ?? group[0]);
    });
}

// The Pro sheet on the web: what is included and the price before the button, two plan choices with nothing pre-selected, the renewal
// terms and an unticked consent directly above the button, links to Terms and Privacy, and "Manage subscription" for someone already
// subscribed. It opens Stripe Checkout (hosted) and never takes a card here. Mocked until billing exists: a failure says so and nothing
// is charged.
export function ProSheet({ state, onClose, from, opener: given }: { state: PlanState; onClose: () => void; from: ProFrom; opener?: HTMLElement | null }) {
  const [interval, setInterval] = useState<Interval | null>(null);
  const [agreed, setAgreed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState<string | null>(null);
  const closeRef = useRef<HTMLButtonElement | null>(null);
  const dialogRef = useRef<HTMLDivElement | null>(null);
  // Focus goes into the sheet when it opens, stays inside while it is open, and goes back to what opened it. Two ways keep it in: the Tab key is
  // wrapped at the first and last stop, and a sentinel at each end catches a browser that tabs past them anyway (Safari does not treat links as
  // Tab stops by default, so "the last stop" is not always the last link: whatever lands on a sentinel is sent to the other end).
  // The caller's onClose is a new function on every render of its parent: kept in a ref, so the effect (and with it the focus) runs once per
  // opening, not once per parent render (each re-run took focus back to Close from whatever the person had reached).
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  // A layout effect, not a passive one: it runs in the commit that puts the sheet in the DOM, before the browser paints or handles any input,
  // so there is no moment when the sheet can be seen or pressed with focus elsewhere and Escape unhandled. It depends on `given` only (stable
  // for one opening), so it never moves focus a second time.
  useLayoutEffect(() => {
    // What opened the sheet: given by ProSheetLazy, which saw it before the chunk was here; else what has focus now.
    const opener = given ?? (document.activeElement instanceof HTMLElement ? document.activeElement : null);
    closeRef.current?.focus();
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") return onCloseRef.current();
      if (e.key !== "Tab") return;
      const box = dialogRef.current;
      if (!box) return;
      const items = tabStops(box);
      if (items.length === 0) return;
      // The Tab order is ours, in every browser: Safari does not Tab to links, buttons or radios by default, so leaving the next stop to the
      // browser stranded focus on the first one it did reach (Close). A radio that has focus counts as its group's one stop.
      const active = document.activeElement as HTMLElement | null;
      const here = active && box.contains(active) ? active : null;
      const stop = here instanceof HTMLInputElement && here.type === "radio" ? items.find((el) => el instanceof HTMLInputElement && el.type === "radio" && el.name === here.name) ?? here : here;
      const at = stop ? items.indexOf(stop) : -1;
      const n = items.length;
      const next = at === -1 ? (e.shiftKey ? items[n - 1] : items[0]) : items[(at + (e.shiftKey ? -1 : 1) + n) % n];
      e.preventDefault();
      next.focus();
    };
    window.addEventListener("keydown", onKey);
    return () => {
      window.removeEventListener("keydown", onKey);
      if (opener?.isConnected) opener.focus();
    };
  }, [given]);
  const wrapTo = (end: "first" | "last") => {
    const items = dialogRef.current ? tabStops(dialogRef.current) : [];
    (end === "first" ? items[0] : items[items.length - 1])?.focus();
  };

  async function open(fn: () => Promise<{ url: string }>) {
    setBusy(true);
    setMsg(null);
    try {
      const { url } = await fn();
      window.location.assign(url);
    } catch {
      setMsg(PRO.billingUnavailable);
    } finally {
      setBusy(false);
    }
  }

  const stripe = state.kind === "pro" && state.source === "stripe";
  const cancelled = state.kind === "pro" && !!state.cancelsAt;
  const failed = state.kind === "pro" && !!state.graceEnds;
  const proOnly = state.kind === "trial" || state.kind === "grace" || state.kind === "paused";
  const apple = state.kind === "pro" && state.source === "apple";
  return createPortal(
    <div className="fixed inset-0 z-[1200] flex items-end justify-center bg-black/60 p-0 sm:items-center sm:p-4" onClick={onClose}>
      <div ref={dialogRef} role="dialog" aria-modal="true" aria-labelledby="pro-title" data-pro-sheet className="max-h-[92vh] w-full max-w-md space-y-4 overflow-y-auto rounded-t-xl border border-neutral-800 bg-neutral-950 p-5 sm:rounded-xl" onClick={(e) => e.stopPropagation()}>
        <div tabIndex={0} data-trap="start" className="sr-only" onFocus={() => wrapTo("last")} />
        <div className="flex items-start justify-between gap-3">
          <div>
            <h2 id="pro-title" className="text-lg font-semibold text-neutral-50">{PRO.title}</h2>
            <p className="mt-1 text-sm text-neutral-400">{proOnly ? PRO_ONLY.subtitle : PRO.subtitle}</p>
          </div>
          <button ref={closeRef} type="button" className={btn} onClick={onClose}>Close</button>
        </div>

        <div>
          <h3 className="text-sm font-semibold text-neutral-200">What's included</h3>
          <ul className="mt-1 list-disc space-y-1 pl-5 text-sm text-neutral-300">
            {(proOnly ? PRO_ONLY.included : proIncluded(state.kind === "free" || state.kind === "lapsed" ? state.months : undefined)).map((x) => <li key={x}>{x}</li>)}
          </ul>
        </div>

        {!stripe && !apple && <DemoLinks links={[DEMO_PLANNER, DEMO_HISTORY, DEMO_TRENDS]} />}

        {stripe || apple ? (
          <div className="space-y-2">
            <p className="text-sm text-neutral-300">
              {failed
                ? `A payment failed. Pro stays on until ${planDate(state.kind === "pro" ? state.graceEnds : null)}; update your card to keep it.`
                : cancelled
                  ? `You cancelled. Pro stays on until ${planDate(state.kind === "pro" ? state.cancelsAt : null)}, and nothing is deleted after.`
                  : `You're subscribed${state.kind === "pro" && state.periodEnd ? `; the current period ends ${planDate(state.periodEnd)}` : ""}.`}
            </p>
            {stripe ? (
              <>
                <button type="button" className={btn} disabled={busy} onClick={() => void open(() => backend.billingPortal())}>{PRO.manageStripe}</button>
                <p className="text-xs text-neutral-500">{PRO.manageStripeHelp}</p>
              </>
            ) : (
              <p className="text-sm text-neutral-400">{PRO.manageApple}</p>
            )}
          </div>
        ) : (
          <div className="space-y-3">
            <fieldset className="grid grid-cols-2 gap-2">
              <legend className="sr-only">Plan</legend>
              {(["year", "month"] as const).map((v) => {
                const o = PRO.options[v];
                return (
                  <label key={v} className={`cursor-pointer rounded-lg border p-3 text-sm focus-within:ring-2 focus-within:ring-emerald-300 ${interval === v ? "border-emerald-500 bg-emerald-950/30" : "border-neutral-700"}`}>
                    <input type="radio" name="pro-interval" className="sr-only" checked={interval === v} onChange={() => {
                      // The consent names the price and period of the choice, so a new choice needs a new tick.
                      setInterval(v);
                      setAgreed(false);
                    }} />
                    <span className="block text-neutral-300">{o.label}</span>
                    <span className="block text-base font-semibold text-neutral-50">{o.price} <span className="text-xs font-normal text-neutral-400">{o.unit}</span></span>
                    {o.extra && <span className="block text-xs text-neutral-500">{o.extra}</span>}
                  </label>
                );
              })}
            </fieldset>
            {interval && (
              <label className="flex items-start gap-2 text-sm text-neutral-300">
                <input type="checkbox" checked={agreed} onChange={(e) => setAgreed(e.target.checked)} className="mt-0.5" />
                <span>
                  {consentText(interval, state)}{" "}
                  <Link to="/terms" className="underline underline-offset-2">Terms</Link> · <Link to="/privacy" className="underline underline-offset-2">Privacy</Link>
                </span>
              </label>
            )}
            <button type="button" className={solid} disabled={!interval || !agreed || busy} onClick={() => interval && void open(() => backend.billingCheckout(interval, from))}>
              {interval ? checkoutLabel(interval) : "Choose a plan"}
            </button>
            <p className="text-xs text-neutral-500">{PRO.underButton} <span data-us-billing>{PRO.usBilling}</span></p>
          </div>
        )}
        {msg && <p role="status" className="text-xs text-amber-300">{msg}</p>}
        <p className="text-xs text-neutral-500">
          {stripe || apple ? (<><Link to="/terms" className="underline underline-offset-2">Terms</Link> · <Link to="/privacy" className="underline underline-offset-2">Privacy</Link> · </>) : null}
          {PRO.notAffiliated}
        </p>
        <div tabIndex={0} data-trap="end" className="sr-only" onFocus={() => wrapTo("first")} />
      </div>
    </div>,
    document.body,
  );
}
