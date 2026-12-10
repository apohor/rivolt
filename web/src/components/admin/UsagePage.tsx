import { useQuery } from "@tanstack/react-query";
import { adminApi } from "../../lib/adminApi";
import { formatAge, funnelReturned, pctOf, type FunnelWeek, type HealthSummary } from "../../lib/adminHealth";
import { Card, ErrorBox, Spinner } from "../ui";

// People › Usage: do people come back, and how each signup week got on. Counts only, from rows the product already
// keeps (the health summary's engagement part); no account is listed here. Moved off Status, which is about health.
export function UsagePage() {
  const q = useQuery({ queryKey: ["admin", "health-summary"], queryFn: () => adminApi.adminHealthSummary(), retry: 1 });
  if (q.isLoading) return <Spinner />;
  if (q.isError || !q.data) return <ErrorBox title="Couldn't load the usage numbers" detail={String((q.error as Error | null)?.message ?? "")} />;
  if (!q.data.engagement) return <Card title="Usage"><p className="text-sm text-neutral-400">This release does not report usage.</p></Card>;
  return <EngagementCard s={q.data} />;
}

function Unavailable({ reason }: { reason?: string }) {
  return <p className="text-sm text-neutral-400">Unavailable{reason ? `: ${reason}` : ""}.</p>;
}

const EMAIL_LABELS: [string, string][] = [
  ["welcome", "Welcome (28 d)"],
  ["setup_first", "Setup reminder 1 (ever)"],
  ["setup_followup", "Setup reminder 2 (ever)"],
  ["statement", "Statement (28 d)"],
];

// Signup funnel by week: how many of each week's signups got to each step. Counts only. "Returned after day 1" is out of
// the signups at least a day old, and is "—" for weeks too old to count (sessions are purged about 30 days after expiry).
function FunnelWeeks({ weeks }: { weeks: FunnelWeek[] }) {
  const now = Date.now();
  const th = "px-1.5 py-1 text-left font-normal text-neutral-400";
  const td = "px-1.5 py-1 tabular-nums text-neutral-200";
  return (
    <div data-funnel className="min-w-0">
      <h3 className="text-xs font-medium text-neutral-300">Signups by week</h3>
      <div className="mt-1 overflow-x-auto">
        <table className="w-full text-xs">
          <thead>
            <tr>
              <th scope="col" className={th}>Week of</th>
              <th scope="col" className={th}>Signed up</th>
              <th scope="col" className={th}>Connected</th>
              <th scope="col" className={th}>First data</th>
              <th scope="col" className={th}>Back, day 1+</th>
            </tr>
          </thead>
          <tbody>
            {weeks.map((w) => {
              const r = funnelReturned(w, now);
              return (
                <tr key={w.week} className="border-t border-neutral-800">
                  <th scope="row" className="px-2 py-1 text-left font-normal text-neutral-300">{w.week}</th>
                  <td className={td}>{w.signups}</td>
                  <td className={td}>{w.connected} · {pctOf(w.connected, w.signups)}</td>
                  <td className={td}>{w.first_data} · {pctOf(w.first_data, w.signups)}</td>
                  <td className={td} title={r.tracked ? undefined : "Not tracked this far back"}>{r.text}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      <p className="mt-1 text-xs text-neutral-500">
        Connected and first data are out of signups. Back, day 1+ is out of the signups at least a day old, and is “—” for weeks older than 4 weeks (not tracked that far back).
      </p>
    </div>
  );
}

function EngagementCard({ s }: { s: HealthSummary }) {
  const e = s.engagement;
  if (!e) return null;
  return (
    <Card title="Do people come back?">
      {e.status !== "ok" ? <Unavailable reason={e.reason} /> : (
        <div className="space-y-3 text-sm" data-engagement>
          <dl className="grid grid-cols-2 gap-x-4 gap-y-3">
            <div><dt className="text-xs text-neutral-400">Seen in 7 days</dt><dd className="text-2xl font-semibold tabular-nums text-neutral-100">{e.active_7d}</dd></div>
            <div><dt className="text-xs text-neutral-400">Seen in 28 days</dt><dd className="text-2xl font-semibold tabular-nums text-neutral-100">{e.active_28d}</dd></div>
            <div><dt className="text-xs text-neutral-400">Connected, no data yet</dt><dd className="font-semibold tabular-nums text-neutral-100">{e.connected_no_data}</dd></div>
            <div><dt className="text-xs text-neutral-400">First drive or charge (7 / 28 d)</dt><dd className="font-semibold tabular-nums text-neutral-100">{e.first_data_7d} / {e.first_data_28d}</dd>{e.median_seconds_to_first_data != null && <dd className="text-xs text-neutral-500">median {formatAge(e.median_seconds_to_first_data)} after connecting</dd>}</div>
          </dl>
          <dl className="grid grid-cols-2 gap-x-4 gap-y-1 text-xs text-neutral-400">
            {EMAIL_LABELS.map(([k, label]) => (
              <div key={k} className="flex justify-between gap-2"><dt>{label}</dt><dd className="tabular-nums text-neutral-200">{e.emails_sent?.[k] ?? 0}</dd></div>
            ))}
          </dl>
          {e.funnel_weeks && e.funnel_weeks.length > 0 && <FunnelWeeks weeks={e.funnel_weeks} />}
          <p className="text-xs text-neutral-500">Seen means a signed-in session was used, not that the truck sent data. Numbers only, no accounts listed.</p>
        </div>
      )}
    </Card>
  );
}
