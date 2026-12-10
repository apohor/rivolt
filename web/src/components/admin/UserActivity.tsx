import { useEffect, useId, useMemo, useRef, useState } from "react";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { agoFrom } from "../../lib/adminFormat";
import { grafanaUserExploreURL } from "../../lib/adminGrafana";
import { errorCount, sessionLabel, timelineText, timelineTone, userActivity, type AdminSession } from "../../lib/adminUserActivity";
import { Card, ErrorBox, Spinner } from "../ui";

// The admin user page's monitoring cards: what is failing for this account now (with log and trace links for the
// last day), the live app sessions (revocable, audited), and one newest-first Timeline of what happened to it.
// Every text from the server is rendered as text and may break anywhere, so a long token never widens the page.

const errText = (e: unknown) => String((e as Error).message);
const link = "text-emerald-300 underline underline-offset-2";
const wrap = "[overflow-wrap:anywhere]";

export function UserErrorsCard({ userID }: { userID: string }) {
  const q = useQuery({ queryKey: ["admin", "user", userID, "errors"], queryFn: () => userActivity.errors(userID), retry: 0 });
  const now = Date.now();
  const from = new Date(now - 24 * 3_600_000).toISOString();
  const to = new Date(now).toISOString();
  const logs = grafanaUserExploreURL(userID, from, to, "logs");
  const traces = grafanaUserExploreURL(userID, from, to, "traces");
  const e = q.data;
  const n = e ? errorCount(e) : 0;
  return (
    <Card title={e && n > 0 ? `Errors (${n})` : "Errors"}>
      <div data-user-errors className={`space-y-3 text-sm ${wrap}`}>
        {q.isLoading && <Spinner />}
        {q.isError && <ErrorBox title="Couldn't load the errors" detail={errText(q.error)} />}
        {e && n === 0 && (
          <p data-errors-none className="text-neutral-400">
            Nothing failing for this account right now{e.failed_imports.length > 0 ? "; the failed imports below were undone" : ""}.
          </p>
        )}
        {e?.reauth.needed && (
          <p data-error="reauth" className="text-rose-300">
            Rivian needs a new sign-in{e.reauth.at ? `, since ${agoFrom(e.reauth.at)}` : ""}.
            {e.reauth.reason && <span className="block text-xs text-neutral-400">{e.reauth.reason}</span>}
          </p>
        )}
        {e?.receipts?.last_error && (
          <p data-error="receipts" className="text-amber-300">
            Receipts sync failing (last try {agoFrom(e.receipts.last_attempt_at)}
            {e.receipts.last_success_at ? `, last success ${agoFrom(e.receipts.last_success_at)}` : ", never succeeded"}).
            <span className="block text-xs text-neutral-400">{e.receipts.last_error}</span>
          </p>
        )}
        {e && e.failed_imports.length > 0 && (
          <div data-error="imports">
            <p className="text-neutral-200">Failed imports</p>
            <ul aria-label="Failed imports" className="mt-1 space-y-1">
              {e.failed_imports.map((f) => (
                <li key={f.id} className={`text-xs ${f.undone ? "text-neutral-500" : "text-neutral-300"}`}>
                  <span title={f.at}>{agoFrom(f.at)}</span> · {f.source}
                  {f.undone ? " · undone" : ""}
                  <span className="block text-neutral-400">{f.error}</span>
                </li>
              ))}
            </ul>
          </div>
        )}
        {(logs || traces) && (
          <p className="text-xs text-neutral-400">
            Last 24 h in Grafana:{" "}
            {logs && <a href={logs} target="_blank" rel="noopener noreferrer" className={link}>logs ↗</a>}
            {logs && traces && " · "}
            {traces && <a href={traces} target="_blank" rel="noopener noreferrer" className={link}>traces ↗</a>}
          </p>
        )}
      </div>
    </Card>
  );
}

export function UserSessionsCard({ userID, name }: { userID: string; name: string }) {
  const qc = useQueryClient();
  const key = ["admin", "user", userID, "sessions"];
  const q = useQuery({ queryKey: key, queryFn: () => userActivity.sessions(userID), retry: 0 });
  const [confirm, setConfirm] = useState<AdminSession | null>(null);
  const [done, setDone] = useState<string | null>(null);
  // One revoke at a time: a second click before React re-renders the disabled button must not post again.
  const inFlight = useRef(false);
  const buttons = useRef(new Map<string, HTMLButtonElement>());
  const dialog = useRef<HTMLDivElement>(null);
  const status = useRef<HTMLParagraphElement>(null);
  const qid = useId();
  const revoke = useMutation({
    mutationFn: (s: AdminSession) => userActivity.revoke(userID, s.id),
    onSuccess: (_r, s) => setDone(`Signed ${name} out of ${sessionLabel(s)}.`),
    onSettled: () => {
      inFlight.current = false;
      void qc.invalidateQueries({ queryKey: key });
      void qc.invalidateQueries({ queryKey: ["admin", "user", userID, "timeline"] });
    },
  });
  useEffect(() => {
    if (confirm) dialog.current?.focus();
  }, [confirm]);
  useEffect(() => {
    if (done) status.current?.focus();
  }, [done]);
  const open = (s: AdminSession) => {
    revoke.reset();
    setDone(null);
    setConfirm(s);
  };
  const back = () => {
    const id = confirm?.id;
    setConfirm(null);
    if (id) requestAnimationFrame(() => buttons.current.get(id)?.focus());
  };
  const go = () => {
    if (!confirm || inFlight.current) return;
    inFlight.current = true;
    const s = confirm;
    setConfirm(null);
    revoke.mutate(s);
  };
  const items = q.data?.items ?? [];
  return (
    <Card title={q.data ? `Sessions (${items.length})` : "Sessions"}>
      <div data-user-sessions className={`space-y-2 text-sm ${wrap}`}>
        {q.isLoading && <Spinner />}
        {q.isError && <ErrorBox title="Couldn't load the sessions" detail={errText(q.error)} />}
        {q.data && items.length === 0 && <p className="text-neutral-400">No live sessions.</p>}
        {items.length > 0 && (
          <ul aria-label="Live sessions" className="space-y-2">
            {items.map((s) => (
              <li key={s.id} data-session={s.id} className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-neutral-800 px-3 py-2">
                <div className="min-w-0">
                  <span className="text-neutral-100">{sessionLabel(s)}</span>
                  <span className="block text-xs text-neutral-400">
                    {s.client} · signed in {agoFrom(s.created_at)} · last used {agoFrom(s.last_seen_at)}
                  </span>
                </div>
                {q.data?.can_revoke && (
                  <button
                    type="button"
                    ref={(el) => {
                      if (el) buttons.current.set(s.id, el);
                      else buttons.current.delete(s.id);
                    }}
                    disabled={revoke.isPending}
                    onClick={() => open(s)}
                    className="rounded-md border border-rose-800 px-2 py-1 text-xs text-rose-300 hover:border-rose-600 disabled:opacity-40"
                  >
                    Revoke…
                  </button>
                )}
              </li>
            ))}
          </ul>
        )}
        {confirm && (
          <div ref={dialog} tabIndex={-1} role="alertdialog" aria-labelledby={qid} className="rounded-md border border-rose-500/40 bg-rose-500/10 p-3 outline-none">
            <p id={qid} className="font-medium text-rose-200">
              Sign {name} out of {sessionLabel(confirm)}? They will need to sign in again there.
            </p>
            <div className="mt-2 flex gap-2">
              <button type="button" disabled={revoke.isPending} onClick={go} className="rounded-md bg-rose-700 px-3 py-1.5 text-sm font-semibold text-white hover:bg-rose-600 disabled:opacity-50">
                Revoke session
              </button>
              <button type="button" onClick={back} className="rounded-md border border-neutral-700 px-3 py-1.5 text-sm text-neutral-200">
                Back
              </button>
            </div>
          </div>
        )}
        {revoke.isPending && <p className="text-xs text-neutral-400">Revoking…</p>}
        {revoke.isError && <ErrorBox title="Couldn't revoke the session" detail={errText(revoke.error)} />}
        {done && revoke.isSuccess && (
          <p ref={status} tabIndex={-1} role="status" data-revoked className="text-xs text-emerald-300 outline-none">
            {done}
          </p>
        )}
        {q.data && !q.data.can_revoke && items.length > 0 && <p className="text-xs text-neutral-400">Revoking sessions is not available on this install.</p>}
      </div>
    </Card>
  );
}

const tone = { bad: "border-rose-700 text-rose-200", admin: "border-emerald-800 text-emerald-200", plain: "border-neutral-700 text-neutral-200" };

export function UserTimelineCard({ userID }: { userID: string }) {
  const q = useInfiniteQuery({
    queryKey: ["admin", "user", userID, "timeline"],
    queryFn: ({ pageParam }) => userActivity.timeline(userID, pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_before ?? undefined,
    retry: 0,
  });
  const items = useMemo(() => q.data?.pages.flatMap((p) => p.items) ?? [], [q.data]);
  return (
    <Card title="Timeline">
      <div data-user-timeline className={`text-sm ${wrap}`}>
        {q.isLoading && <Spinner />}
        {q.isError && <ErrorBox title="Couldn't load the timeline" detail={errText(q.error)} />}
        {q.data && items.length === 0 && <p className="text-neutral-400">Nothing recorded yet.</p>}
        {items.length > 0 && (
          <ol aria-label="Timeline, newest first" className="space-y-1">
            {items.map((it) => (
              <li key={`${it.kind}/${it.key}`} data-kind={it.kind} className={`flex flex-wrap items-baseline gap-x-3 border-l-2 pl-3 ${tone[timelineTone(it)]}`}>
                <time dateTime={it.at} title={new Date(it.at).toLocaleString()} className="w-16 shrink-0 text-xs text-neutral-400">
                  {agoFrom(it.at)}
                </time>
                <span className="min-w-0">{timelineText(it)}</span>
              </li>
            ))}
          </ol>
        )}
        {q.hasNextPage && (
          <button type="button" disabled={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()} className="mt-3 rounded-md border border-neutral-700 px-3 py-1.5 text-sm text-neutral-200 hover:border-neutral-500 disabled:opacity-40">
            {q.isFetchingNextPage ? "Loading…" : "Load older"}
          </button>
        )}
      </div>
    </Card>
  );
}
