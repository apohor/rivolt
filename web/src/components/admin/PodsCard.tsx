import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { agoFrom } from "../../lib/adminFormat";
import { fetchPods, podNotes, podsLine, podSummary, podTone, summaryLine, unheldLine } from "../../lib/adminPods";
import { HealthRows, Section, StatusLine } from "./kit";
import { Spinner } from "../ui";

// Fleet › Pods: how many vehicles and account groups each pod streams now, against the even split, and the vehicles
// that lost their pod recently and are not streamed. One status line with the worst of it, then a row per pod. Read
// every 30 s.
export function PodsCard() {
  const q = useQuery({ queryKey: ["admin", "fleet", "pods"], queryFn: fetchPods, refetchInterval: 30_000, retry: 0 });
  const p = q.data;
  if (q.isLoading) return <Spinner />;
  if (q.isError || !p) {
    return (
      <div data-admin-pods className="min-w-0 space-y-5">
        <StatusLine tone="unknown" text="Couldn't load the pods" detail={String((q.error as Error | null)?.message ?? "")} />
      </div>
    );
  }
  const sum = podSummary(p);
  const line = podsLine(p);
  return (
    <div data-admin-pods className="min-w-0 space-y-5 [overflow-wrap:anywhere]">
      <StatusLine tone={line.tone} text={line.text} detail={line.detail}>
        {line.toVehicles && (
          <Link to="/admin/fleet/vehicles" className="adm-btn" data-kind="main">
            Open Vehicles
          </Link>
        )}
      </StatusLine>
      <Section title="Pods" id="fleet-pods">
        <p data-pods-summary className="mb-2 text-sm tabular-nums text-[var(--adm-dim)]">
          {summaryLine(sum)}
        </p>
        {p.pods.length > 0 && (
          <HealthRows
            label="Pods"
            rows={p.pods.map((x) => {
              const share = sum.vehicles ? Math.round((x.vehicles / sum.vehicles) * 100) : 0;
              const tone = podTone(x);
              return {
                id: `pod-${x.pod}`,
                tone,
                mark: x.draining && tone !== "warn" ? "DRAIN" : undefined,
                label: x.pod.split("-").pop() ?? x.pod,
                text: (
                  <div data-pod={x.pod} className="space-y-1">
                    <div className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
                      <span className="min-w-0 font-mono text-xs text-[var(--adm-ink)] [overflow-wrap:anywhere]">{x.pod}</span>
                      <span className="tabular-nums text-xs">
                        {x.vehicles} {x.vehicles === 1 ? "vehicle" : "vehicles"} · {x.accounts} {x.accounts === 1 ? "account" : "accounts"}
                      </span>
                    </div>
                    <div className="h-1.5 rounded-full bg-[var(--adm-line)]" aria-hidden>
                      <div className="h-1.5 rounded-full bg-[var(--adm-fill)]" style={{ width: `${share}%` }} />
                    </div>
                    <div className="flex flex-wrap gap-x-3 gap-y-0.5 text-xs text-[var(--adm-label)]">
                      {x.started_at && <span>started {agoFrom(x.started_at)}</span>}
                      {x.generation && <span className="min-w-0 [overflow-wrap:anywhere]">template {x.generation}</span>}
                      {podNotes(x).map((n) => (
                        <span key={n.text} className={n.tone === "warn" ? "adm-tone-warn" : "adm-tone-act"}>
                          {n.text}
                        </span>
                      ))}
                    </div>
                  </div>
                ),
              };
            })}
          />
        )}
        <p data-pods-unheld className={`mt-2 text-sm ${p.unheld > 0 ? "adm-tone-bad" : "text-[var(--adm-label)]"}`}>
          {unheldLine(p)}
        </p>
        <p className="mt-1 text-xs text-[var(--adm-label)]">Refreshes every 30 s.</p>
      </Section>
    </div>
  );
}
