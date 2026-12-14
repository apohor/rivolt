import { useState } from "react";
import { Link } from "react-router-dom";
import type { PlanState } from "../lib/plan";
import { pausedBanner } from "../lib/proCopy";
import { ProSheet, ProSheetPreload } from "./ProSheetLazy";

// Shown in place of an account's own pages while its recording is paused (Pro-only model, docs/PRO_ONLY_MODEL.md sections 3 and 5): the trial
// and its grace are over and nothing is paid. Never blank and never an error: it says what happened, that nothing is deleted, and the two ways
// forward (subscribe, or look at the demo). Export and deletion stay open from Settings.
export function PausedView({ state }: { state: Extract<PlanState, { kind: "paused" }> }) {
  const [open, setOpen] = useState(false);
  return (
    <section data-paused-view className="mx-auto max-w-xl space-y-3 py-6">
      <h1 className="text-lg font-medium text-neutral-100">Recording is paused</h1>
      <p className="text-sm text-neutral-300">{pausedBanner(state)}</p>
      <p className="text-sm text-neutral-400">Time while recording was paused is not backfilled. Your export and account deletion stay free any time.</p>
      <div className="flex flex-wrap gap-3 pt-1">
        <ProSheetPreload />
        <button type="button" className="rounded-md bg-sky-600 px-3 py-1.5 text-sm font-medium text-white hover:bg-sky-500" onClick={() => setOpen(true)}>
          Subscribe
        </button>
        <Link to="/demo" className="rounded-md border border-neutral-700 px-3 py-1.5 text-sm text-neutral-200 hover:border-neutral-500">See the demo</Link>
        <Link to="/settings#export" className="rounded-md border border-neutral-700 px-3 py-1.5 text-sm text-neutral-200 hover:border-neutral-500">Export everything</Link>
      </div>
      {open && <ProSheet from="lapse_banner" state={state} onClose={() => setOpen(false)} />}
    </section>
  );
}
