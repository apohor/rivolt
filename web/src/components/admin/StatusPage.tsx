import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { adminApi } from "../../lib/adminApi";
import { fleet } from "../../lib/adminFleet";
import { fetchPods } from "../../lib/adminPods";
import { drBadge, fetchDRStatus } from "../../lib/drStatus";
import { useAdminOnly, grafanaBaseURL } from "../../lib/config";
import { agoFrom } from "../../lib/adminFormat";
import { actionLabel } from "../../lib/adminAudit";
import { rivianBreakerLines, rivianNowAlarm, rivianNowLine } from "../../lib/adminHealth";
import { statusLine, statusRows, type StatusAction, type StatusInputs } from "../../lib/adminStatus";
import { useNames } from "../AdminAuditNext";
import { HealthRows, Section, StatusLine } from "./kit";
import { Spinner } from "../ui";

const EVERY = 30_000;

// Status: is everything OK, and what to do if not. One line that names the worst thing with the action that fits it
// (the /dr page's shape), then the rows it is made of, the Rivian detail, and the most recent admin actions. Every part
// refreshes by itself; a part that could not be read shows as ?, never as OK.
export function StatusPage() {
  const adminOnly = useAdminOnly();
  const onAdminHost = !adminOnly.loading && adminOnly.only;
  const health = useQuery({ queryKey: ["admin", "health-summary"], queryFn: () => adminApi.adminHealthSummary(), refetchInterval: EVERY, retry: 1 });
  const dr = useQuery({ queryKey: ["admin", "dr-status"], queryFn: ({ signal }) => fetchDRStatus(signal), enabled: onAdminHost, refetchInterval: EVERY, retry: 0 });
  const errors = useQuery({ queryKey: ["admin", "fleet", "errors"], queryFn: fleet.errors, refetchInterval: EVERY, retry: 0 });
  const idp = useQuery({ queryKey: ["admin", "idp-failures"], queryFn: () => adminApi.adminIdpFailures(), refetchInterval: EVERY, retry: 0 });
  const pods = useQuery({ queryKey: ["admin", "fleet", "pods"], queryFn: fetchPods, refetchInterval: EVERY, retry: 0 });
  const pending = useQuery({ queryKey: ["admin", "signup-requests", "pending"], queryFn: () => adminApi.adminListSignupRequests("pending"), refetchInterval: EVERY, retry: 0 });
  const cap = useQuery({ queryKey: ["admin", "signup-cap"], queryFn: adminApi.adminSignupCapGet, refetchInterval: EVERY, retry: 0 });
  const grafana = grafanaBaseURL();

  if (health.isLoading) return <Spinner />;
  // React Query keeps the last good summary when a refetch fails: a failed read must not leave an old "OK" on screen.
  if (health.isError || !health.data) {
    const why = String((health.error as Error | null)?.message ?? "");
    const last = health.data ? `Last read ${agoFrom(health.data.generated_at)}; nothing from it is shown, since it may be out of date.` : "";
    return (
      <div data-admin-status>
        <StatusLine tone="unknown" text="Can't read the health summary" detail={[why, last].filter(Boolean).join(" ")}>
          <button type="button" className="adm-btn" data-kind="main" onClick={() => void health.refetch()} disabled={health.isFetching}>
            {health.isFetching ? "Checking…" : "Try again"}
          </button>
        </StatusLine>
      </div>
    );
  }
  const s = health.data;
  // A part still loading is left out rather than shown as ?; one that failed is ?.
  const read = <T,>(q: { isLoading: boolean; isError: boolean; data?: T }): T | null | undefined => (q.isLoading ? undefined : q.isError ? null : q.data);
  const inputs: StatusInputs = {
    health: s,
    ...(onAdminHost && !dr.isLoading ? { failover: dr.isError ? null : drBadge(dr.data ?? null) } : {}),
    errors: read(errors),
    idpFailures: idp.isLoading ? undefined : idp.isError ? null : (idp.data ?? []).length,
    pods: read(pods),
    ...(pending.isLoading ? {} : { signups: pending.isError ? null : { pending: pending.data?.requests.length ?? 0, ...(cap.isError ? { capUnread: true } : cap.data ? { used: cap.data.used, limit: cap.data.signup_cap.limit } : {}) } }),
    grafana: grafana || undefined,
  };
  const rows = statusRows(inputs);
  const line = statusLine(rows, inputs);
  const version = s.version ? `v${s.version.replace(/^v/, "")}` : "version unknown";
  return (
    <div data-admin-status className="space-y-5">
      <StatusLine
        tone={line.tone}
        text={line.text}
        detail={
          <>
            {line.detail && <span className="block">{line.detail}</span>}
            <span className="block text-[var(--adm-label)]">Checked {agoFrom(s.generated_at)} · Rivolt {version} · refreshes every 30 s</span>
          </>
        }
      >
        {line.action && <ActionLink a={line.action} main />}
        {line.more && <ActionLink a={line.more} />}
        <button type="button" className="adm-btn" onClick={() => void health.refetch()} disabled={health.isFetching}>
          {health.isFetching ? "Checking…" : "Refresh"}
        </button>
      </StatusLine>

      <Section title="Health" id="status-health">
        <HealthRows label="Health" rows={rows.map((r) => ({ id: r.id, tone: r.tone, label: r.label, text: r.text, action: r.action ? <ActionLink a={r.action} small /> : undefined }))} />
      </Section>

      <RivianDetail s={s} />
      <Recent />
    </div>
  );
}

function ActionLink({ a, main, small }: { a: StatusAction; main?: boolean; small?: boolean }) {
  const cls = small ? "text-sm text-[var(--adm-act)] underline-offset-2 hover:underline" : "adm-btn";
  const kind = main ? "main" : undefined;
  if (a.href) {
    const external = /^https?:/.test(a.href) || a.href === "/dr";
    return (
      <a href={a.href} className={cls} data-kind={kind} {...(external ? { target: "_blank", rel: "noopener noreferrer" } : {})}>
        {a.label}
      </a>
    );
  }
  return (
    <Link to={a.to!} className={cls} data-kind={kind}>
      {a.label}
    </Link>
  );
}

// The Rivian detail behind the row: the last 15 minutes, the breakers that are not closed, and the day's calls by result.
function RivianDetail({ s }: { s: import("../../lib/adminHealth").HealthSummary }) {
  const r = s.rivian;
  if (r.status !== "ok") return null;
  const classes = Object.entries(r.results ?? {}).sort((a, b) => b[1] - a[1]);
  const sum = (m?: Record<string, number>) => Math.round(Object.values(m ?? {}).reduce((n, x) => n + x, 0));
  return (
    <Section title={`Rivian calls, last ${r.window || "24h"}`} id="status-rivian">
      <div className="adm-card space-y-3 p-4 text-sm" data-rivian-detail>
        {r.now && (
          <div data-rivian-now>
            <div className="text-xs text-[var(--adm-label)]">Last {r.now.window === "15m" ? "15 min" : r.now.window}</div>
            <div className={`tabular-nums ${rivianNowAlarm(r.now) ? "adm-tone-bad" : "text-[var(--adm-ink)]"}`}>{rivianNowLine(r.now)}</div>
            {rivianBreakerLines(r.now).map((l) => (
              <div key={l} data-rivian-breaker className="adm-tone-bad text-xs [overflow-wrap:anywhere]">{l}</div>
            ))}
          </div>
        )}
        <dl className="grid grid-cols-2 gap-x-4 gap-y-2 sm:grid-cols-4">
          <Stat label="Calls" value={sum(r.results).toLocaleString()} />
          <Stat label="Error rate" value={r.error_rate == null ? "no calls" : `${(r.error_rate * 100).toFixed(1)}%`} />
          <Stat label="Breaker trips" value={String(sum(r.breaker_trips))} />
          <Stat label="Held by our limiter" value={String(sum(r.rate_limited))} />
        </dl>
        {classes.length > 0 && (
          <ul aria-label="Calls by result" className="space-y-1 text-xs text-[var(--adm-dim)]">
            {classes.map(([k, c]) => (
              <li key={k} className="flex justify-between gap-3"><span>{k}</span><span className="tabular-nums">{Math.round(c).toLocaleString()}</span></li>
            ))}
          </ul>
        )}
      </div>
    </Section>
  );
}

function Stat({ label, value }: { label: string; value: string }) {
  return (
    <div>
      <dt className="text-xs text-[var(--adm-label)]">{label}</dt>
      <dd className="font-semibold tabular-nums text-[var(--adm-ink)]">{value}</dd>
    </div>
  );
}

// The last admin actions, newest first, with a link to the whole audit log.
function Recent() {
  const q = useQuery({ queryKey: ["admin", "audit", "recent"], queryFn: () => adminApi.adminAudit({ limit: 8 }), refetchInterval: EVERY, retry: 0 });
  const rows = q.data?.items ?? [];
  const name = useNames(rows);
  return (
    <Section title="Recent" id="status-recent">
      <div className="adm-card p-4 text-sm" data-status-recent>
        {q.isLoading && <Spinner />}
        {q.isError && <p className="text-[var(--adm-dim)]">Couldn't load the audit log.</p>}
        {q.data && rows.length === 0 && <p className="text-[var(--adm-dim)]">No admin actions recorded yet.</p>}
        {rows.length > 0 && (
          <ul className="space-y-1.5">
            {rows.map((r) => {
              const about = name(r.target_user_id) ?? r.target_id ?? "";
              const failed = r.outcome != null && r.outcome !== "ok" && r.outcome !== "success";
              return (
                <li key={r.id} data-recent={r.id} className="flex flex-wrap gap-x-2 [overflow-wrap:anywhere]">
                  <span className="w-16 shrink-0 tabular-nums text-[var(--adm-label)]" title={new Date(r.at).toLocaleString()}>{agoFrom(r.at)}</span>
                  <span className="text-[var(--adm-ink)]">{name(r.actor_user_id)}</span>
                  <span className="text-[var(--adm-dim)]">{actionLabel(r.action)}{about ? ` · ${about}` : ""}</span>
                  {failed && <span className="adm-tone-bad">{r.outcome}</span>}
                </li>
              );
            })}
          </ul>
        )}
        <p className="mt-3"><Link to="/admin/audit" className="text-[var(--adm-act)] underline-offset-2 hover:underline">Audit log</Link></p>
      </div>
    </Section>
  );
}
