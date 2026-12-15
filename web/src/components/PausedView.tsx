import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { backend } from "../lib/api";
import { Link } from "react-router-dom";
import type { PlanState } from "../lib/plan";
import { ProSheet, ProSheetPreload } from "./ProSheetLazy";

// Shown in place of an account's own pages while its recording is paused (Pro-only model, docs/PRO_ONLY_MODEL.md sections 3 and 5): the trial
// and its grace are over and nothing is paid. Never blank and never an error: it says what happened, that nothing is deleted, and the two ways
// forward (subscribe, or look at the demo). Export and deletion stay open from Settings.
// The account's live public trip links, with a way to turn each off: always available, like export and deletion. Nothing shows when there are none
// (or where trip links are off: the list answers 404).
function SharedLinks() {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["trip-shares", "live"], queryFn: () => backend.tripShareLive(), retry: false });
  const revoke = useMutation({
    mutationFn: (id: string) => backend.tripShareRevoke(id),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["trip-shares", "live"] }),
  });
  const links = q.data?.links ?? [];
  if (links.length === 0) return null;
  return (
    <div data-shared-links className="space-y-2 pt-3">
      <h2 className="text-sm font-medium text-neutral-200">Shared links</h2>
      <p className="text-xs text-neutral-400">These public links to your trips are still on. Turn off any you no longer want to share.</p>
      <ul className="space-y-1">
        {links.map((l) => (
          <li key={l.id} className="flex items-center justify-between gap-2 text-sm text-neutral-300">
            <span className="truncate">{l.title || "Trip"}</span>
            <button type="button" className="shrink-0 underline underline-offset-2 disabled:opacity-50" disabled={revoke.isPending} onClick={() => revoke.mutate(l.id)}>
              Turn off
            </button>
          </li>
        ))}
      </ul>
      {revoke.isError && <p role="alert" className="text-xs text-red-300">Couldn't turn that link off. Try again.</p>}
    </div>
  );
}

export function PausedView({ state }: { state: Extract<PlanState, { kind: "paused" }> }) {
  const [open, setOpen] = useState(false);
  return (
    <section data-paused-view className="mx-auto max-w-xl space-y-3 py-6">
      <h1 className="text-lg font-medium text-neutral-100">Recording is paused</h1>
      <p className="text-sm text-neutral-300">Your history is kept. Subscribe and recording resumes and everything shows again.</p>
      <p className="text-sm text-neutral-400">Time while recording was paused is not backfilled. Your export and account deletion stay free any time.</p>
      <div className="flex flex-wrap gap-3 pt-1">
        <ProSheetPreload />
        <button type="button" className="rounded-md bg-sky-600 px-3 py-1.5 text-sm font-medium text-white hover:bg-sky-500" onClick={() => setOpen(true)}>
          Subscribe
        </button>
        <Link to="/demo" className="rounded-md border border-neutral-700 px-3 py-1.5 text-sm text-neutral-200 hover:border-neutral-500">See the demo</Link>
        <Link to="/settings#export" className="rounded-md border border-neutral-700 px-3 py-1.5 text-sm text-neutral-200 hover:border-neutral-500">Export everything</Link>
      </div>
      <SharedLinks />
      {open && <ProSheet from="lapse_banner" state={state} onClose={() => setOpen(false)} />}
    </section>
  );
}

// Settings > Rivian account for a paused account that has no Rivian sign-in: nothing is recorded until it subscribes, so the sign-in form
// would only invite a login that records nothing. It says so and offers the subscription instead.
export function SubscribeToConnect({ state }: { state: Extract<PlanState, { kind: "paused" }> }) {
  const [open, setOpen] = useState(false);
  return (
    <div data-subscribe-to-connect className="space-y-2">
      <p className="text-sm text-neutral-300">Subscribe to connect your Rivian account. Recording is paused until you do, and your history is kept.</p>
      <ProSheetPreload />
      <button type="button" className="rounded-md bg-sky-600 px-3 py-1.5 text-sm font-medium text-white hover:bg-sky-500" onClick={() => setOpen(true)}>
        Subscribe
      </button>
      {open && <ProSheet from="lapse_banner" state={state} onClose={() => setOpen(false)} />}
    </div>
  );
}
