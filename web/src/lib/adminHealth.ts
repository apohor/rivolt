// The admin home's "is everything OK?" logic: the response of GET /api/admin/health-summary
// (internal/adminhealth) and the rules that turn it into an overall verdict. Each section can be
// "unavailable" on its own; that is shown as a gap, never as healthy.
export type Section = { status: "ok" | "unavailable"; reason?: string };
export type HealthSummary = {
  generated_at: string;
  version: string;
  alerts: Section & { items: { name: string; severity: string; since: string }[] };
  kill_switch: Section & { paused: boolean };
  rivian: Section & {
    window: string;
    results: Record<string, number>;
    error_rate: number | null;
    breaker_state: number | null; // 0 closed, 1 half open, 2 open (worst across pods)
    breaker_trips: Record<string, number>;
    rate_limited: Record<string, number>;
    // The last 15 minutes, and the pods whose breaker is not closed now. Absent when its queries failed or the
    // release predates it.
    now?: RivianNow;
  };
  vehicles: Section & { leased: number; streaming: number };
  disk: Section & { used_pct: number | null };
  backup: Section & { age_seconds: number | null };
  // Counts only, from rows the product already keeps. Absent on a server that predates it.
  engagement?: Section & {
    active_7d: number;
    active_28d: number;
    connected_no_data: number;
    first_data_7d: number;
    first_data_28d: number;
    median_seconds_to_first_data: number | null;
    emails_sent: Record<string, number>;
    // Last 8 signup weeks, oldest first. Counts only. Absent on a server that predates it.
    funnel_weeks?: FunnelWeek[];
  };
};

export type RivianNow = {
  window: string;
  results: Record<string, number>;
  error_rate: number | null;
  rate_limited: Record<string, number>;
  breakers: { pod: string; state: number }[]; // 1 half open, 2 open; worst first
};

// rivianNowLine is the "last 15 min" summary under the Rivian card: calls, error rate, and calls our own limiter held
// back (rate_limited counts those; Rivian's own 429s are an error class among the calls).
export function rivianNowLine(n: RivianNow): string {
  const sum = (m: Record<string, number>) => Object.values(m ?? {}).reduce((a, x) => a + x, 0);
  const calls = Math.round(sum(n.results));
  const parts = [`${calls.toLocaleString()} ${calls === 1 ? "call" : "calls"}`];
  if (n.error_rate != null) parts.push(`${(n.error_rate * 100).toFixed(1)}% errors`);
  parts.push(`${Math.round(sum(n.rate_limited)).toLocaleString()} held by our limiter`);
  return parts.join(" · ");
}

// RIVIAN_NOW_ALARM: the 15-minute line turns red at this error rate, once there are at least RIVIAN_NOW_MIN_CALLS
// calls (1 failure out of 2 is no outage).
export const RIVIAN_NOW_ALARM = 0.2;
export const RIVIAN_NOW_MIN_CALLS = 20;

export function rivianNowAlarm(n: RivianNow): boolean {
  const calls = Object.values(n.results ?? {}).reduce((a, x) => a + x, 0);
  return n.error_rate != null && n.error_rate >= RIVIAN_NOW_ALARM && calls >= RIVIAN_NOW_MIN_CALLS;
}

// rivianBreakerLines names the pods whose breaker is open, then half open; empty when all are closed.
export function rivianBreakerLines(n: RivianNow): string[] {
  const pods = (st: number) => (n.breakers ?? []).filter((b) => b.state === st).map((b) => b.pod || "unnamed pod");
  const out: string[] = [];
  const open = pods(2);
  const half = pods(1);
  if (open.length) out.push(`Breaker open on ${open.join(", ")}`);
  if (half.length) out.push(`Breaker half open on ${half.join(", ")}`);
  return out;
}

// One signup week (Monday, UTC): returned_day2 is out of day2_eligible (signups at least a day old), not out of signups.
export type FunnelWeek = { week: string; signups: number; connected: number; first_data: number; day2_eligible: number; returned_day2: number };

// Session records are purged about 30 days after they expire, so "returned after day 1" undercounts for older weeks.
export const FUNNEL_RETURNED_TRACKED_DAYS = 28;

export const pctOf = (n: number, d: number): string => (d > 0 ? `${Math.round((n / d) * 100)}%` : "—");

// The "returned after day 1" cell: "—" for a week too old to be counted reliably, or with nobody old enough yet.
export function funnelReturned(w: FunnelWeek, nowMs: number): { text: string; tracked: boolean } {
  const ageDays = (nowMs - new Date(`${w.week}T00:00:00Z`).getTime()) / 86_400_000;
  if (!(ageDays <= FUNNEL_RETURNED_TRACKED_DAYS)) return { text: "—", tracked: false };
  if (w.day2_eligible <= 0) return { text: "—", tracked: true };
  return { text: `${w.returned_day2} of ${w.day2_eligible} · ${pctOf(w.returned_day2, w.day2_eligible)}`, tracked: true };
}

export type Tone = "ok" | "warn" | "bad" | "unknown";
export type Check = { id: string; label: string; tone: Tone; detail: string };

const HOUR = 3600;
// Thresholds, in one place.
export const T = {
  errorWarn: 0.1,
  errorBad: 0.3,
  diskWarn: 85,
  diskBad: 95,
  backupWarnH: 26, // a daily backup is late after a day plus slack
  backupBadH: 48,
};

export function formatAge(seconds: number): string {
  if (seconds < 90) return `${Math.round(seconds)}s`;
  if (seconds < 90 * 60) return `${Math.round(seconds / 60)}m`;
  if (seconds < 48 * HOUR) return `${Math.round(seconds / HOUR)}h`;
  return `${Math.round(seconds / (24 * HOUR))}d`;
}

export function checks(s: HealthSummary): Check[] {
  const out: Check[] = [];

  if (s.alerts.status !== "ok") out.push({ id: "alerts", label: "Alerts", tone: "unknown", detail: s.alerts.reason || "unavailable" });
  else if (s.alerts.items.length === 0) out.push({ id: "alerts", label: "Alerts", tone: "ok", detail: "none firing" });
  else {
    const critical = s.alerts.items.some((a) => a.severity === "critical" || a.severity === "page");
    out.push({ id: "alerts", label: "Alerts", tone: critical ? "bad" : "warn", detail: `${s.alerts.items.length} firing` });
  }

  if (s.kill_switch.status !== "ok") out.push({ id: "kill", label: "Kill switch", tone: "unknown", detail: s.kill_switch.reason || "unavailable" });
  else out.push({ id: "kill", label: "Kill switch", tone: s.kill_switch.paused ? "bad" : "ok", detail: s.kill_switch.paused ? "Rivian calls are paused" : "calls flowing" });

  const r = s.rivian;
  if (r.status !== "ok") out.push({ id: "rivian", label: "Rivian calls", tone: "unknown", detail: r.reason || "unavailable" });
  else {
    const open = r.breaker_state === 2;
    const half = r.breaker_state === 1;
    const rate = r.error_rate;
    let tone: Tone = "ok";
    if (open || (rate != null && rate >= T.errorBad)) tone = "bad";
    else if (half || (rate != null && rate >= T.errorWarn)) tone = "warn";
    const detail = open ? "breaker open" : half ? "breaker half open" : rate == null ? "no calls in the window" : `${(rate * 100).toFixed(1)}% errors`;
    out.push({ id: "rivian", label: "Rivian calls", tone, detail });
  }

  const v = s.vehicles;
  if (v.status !== "ok") out.push({ id: "vehicles", label: "Vehicles", tone: "unknown", detail: v.reason || "unavailable" });
  else {
    const tone: Tone = v.leased === 0 || v.streaming >= v.leased ? "ok" : v.streaming === 0 ? "bad" : "warn";
    out.push({ id: "vehicles", label: "Vehicles", tone, detail: `${v.streaming} streaming of ${v.leased} leased` });
  }

  const d = s.disk;
  if (d.status !== "ok" || d.used_pct == null) out.push({ id: "disk", label: "Database disk", tone: "unknown", detail: d.reason || "unavailable" });
  else out.push({ id: "disk", label: "Database disk", tone: d.used_pct >= T.diskBad ? "bad" : d.used_pct >= T.diskWarn ? "warn" : "ok", detail: `${d.used_pct.toFixed(0)}% used` });

  const b = s.backup;
  if (b.status !== "ok" || b.age_seconds == null) out.push({ id: "backup", label: "Backup", tone: "unknown", detail: b.reason || "unavailable" });
  else {
    const h = b.age_seconds / HOUR;
    out.push({ id: "backup", label: "Backup", tone: h >= T.backupBadH ? "bad" : h >= T.backupWarnH ? "warn" : "ok", detail: `last ${formatAge(b.age_seconds)} ago` });
  }
  return out;
}

export type Verdict = { tone: Tone; headline: string };

// Bad beats warn beats unknown beats ok; "unknown" (a section could not be read) never reads as healthy.
export function verdict(cs: Check[]): Verdict {
  const bad = cs.filter((c) => c.tone === "bad");
  const warn = cs.filter((c) => c.tone === "warn");
  const unknown = cs.filter((c) => c.tone === "unknown");
  if (bad.length) return { tone: "bad", headline: `${bad.length + warn.length} need${bad.length + warn.length === 1 ? "s" : ""} attention: ${[...bad, ...warn].map((c) => c.label).join(", ")}` };
  if (warn.length) return { tone: "warn", headline: `${warn.length} need${warn.length === 1 ? "s" : ""} a look: ${warn.map((c) => c.label).join(", ")}` };
  if (unknown.length) {
    const detail = unknown.length === cs.length ? "no check could be read" : `${unknown.map((c) => c.label).join(", ")} could not be read`;
    return { tone: "unknown", headline: `Nothing wrong found, but ${detail}` };
  }
  return { tone: "ok", headline: "Everything looks OK" };
}
