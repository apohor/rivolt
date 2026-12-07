import { useQuery } from "@tanstack/react-query";
import { agoFrom } from "../../lib/adminFormat";
import { fetchPods, podNotes, podSummary } from "../../lib/adminPods";
import { Card, ErrorBox, Spinner } from "../ui";

// "Streaming by pod" above the Vehicles list: how many vehicles and account groups each pod streams now, against
// the even split, and the vehicles that lost their pod recently and are not streamed. Read every 30 s.
export function PodsCard() {
  const q = useQuery({ queryKey: ["admin", "fleet", "pods"], queryFn: fetchPods, refetchInterval: 30_000, retry: 0 });
  const p = q.data;
  const sum = p ? podSummary(p) : null;
  return (
    <Card title="Streaming by pod">
      <div data-admin-pods className="min-w-0 space-y-3 text-sm [overflow-wrap:anywhere]">
        {q.isLoading && <Spinner />}
        {q.isError && <ErrorBox title="Couldn't load the pods" detail={String((q.error as Error).message)} />}
        {p && sum && (
          <>
            <p data-pods-summary className="tabular-nums text-neutral-300">
              {sum.vehicles} {sum.vehicles === 1 ? "vehicle" : "vehicles"} on {sum.running} running {sum.running === 1 ? "pod" : "pods"}
              {sum.running > 1 ? `, even split ${sum.even} each` : ""}
            </p>
            {p.pods.length === 0 ? (
              <p className="text-neutral-400">No pod is streaming.</p>
            ) : (
              <ul aria-label="Pods" className="divide-y divide-neutral-800">
                {p.pods.map((x) => {
                  const share = sum.vehicles ? Math.round((x.vehicles / sum.vehicles) * 100) : 0;
                  return (
                    <li key={x.pod} data-pod={x.pod} className="space-y-1 py-2">
                      <div className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
                        <span className="min-w-0 font-mono text-xs text-neutral-100 [overflow-wrap:anywhere]">{x.pod}</span>
                        <span className="tabular-nums text-xs text-neutral-300">
                          {x.vehicles} {x.vehicles === 1 ? "vehicle" : "vehicles"} · {x.accounts} {x.accounts === 1 ? "account" : "accounts"}
                        </span>
                      </div>
                      <div className="h-1.5 rounded-full bg-neutral-800" aria-hidden>
                        <div className="h-1.5 rounded-full bg-emerald-600" style={{ width: `${share}%` }} />
                      </div>
                      <div className="flex flex-wrap gap-x-3 gap-y-0.5 text-xs">
                        {x.started_at && <span className="text-neutral-400">started {agoFrom(x.started_at)}</span>}
                        {x.generation && <span className="text-neutral-400">template {x.generation}</span>}
                        {podNotes(x).map((n) => (
                          <span key={n.text} className={n.tone === "warn" ? "text-amber-300" : "text-sky-300"}>{n.text}</span>
                        ))}
                      </div>
                    </li>
                  );
                })}
              </ul>
            )}
            <p data-pods-unheld className={p.unheld > 0 ? "text-rose-300" : "text-neutral-400"}>
              {p.unheld === 0
                ? `No vehicle lost its pod in the last ${p.moved_within_hours === 1 ? "hour" : `${p.moved_within_hours} h`}.`
                : `${p.unheld} ${p.unheld === 1 ? "vehicle" : "vehicles"} lost ${p.unheld === 1 ? "its pod" : "their pod"} in the last ${p.moved_within_hours === 1 ? "hour" : `${p.moved_within_hours} h`} and ${p.unheld === 1 ? "is" : "are"} not streamed now.`}
            </p>
          </>
        )}
      </div>
    </Card>
  );
}
