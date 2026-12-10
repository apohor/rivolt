// The admin Status page's rules: the health rows it shows, and the one status line (with its one action) that the
// worst row turns into, like the /dr page. Pure, so every case is unit-tested; the page only fetches and renders.
//
// Inputs are what the page could read: the health summary is required (no summary, no page); the others are optional
// and `null` means "asked and could not read it" (shown as ?), `undefined` means "not asked here" (row left out).
import { checks, formatAge, rivianBreakerLines, rivianNowLine, type Check, type HealthSummary } from "./adminHealth";
import type { DRBadge } from "./drStatus";
import type { FleetErrors } from "./adminFleet";
import { podSummary, summaryLine, type AdminPods } from "./adminPods";

export type StatusTone = "ok" | "warn" | "bad" | "unknown";
export type StatusAction = { label: string; to?: string; href?: string };
export type StatusRow = { id: string; tone: StatusTone; label: string; text: string; action?: StatusAction };
export type StatusLineView = { tone: StatusTone; text: string; detail?: string; action?: StatusAction; more?: StatusAction };

export type StatusInputs = {
  health: HealthSummary;
  failover?: DRBadge | null;
  errors?: FleetErrors | null;
  idpFailures?: number | null;
  pods?: AdminPods | null;
  signups?: { pending: number; used?: number; limit?: number; capUnread?: boolean } | null;
  grafana?: string;
};

const RANK: Record<StatusTone, number> = { bad: 3, warn: 2, unknown: 1, ok: 0 };
const worst = (...ts: StatusTone[]): StatusTone => ts.reduce((a, b) => (RANK[b] > RANK[a] ? b : a), "ok");
const plural = (n: number, one: string, many: string) => `${n.toLocaleString()} ${n === 1 ? one : many}`;
// The kill switch's editor on Settings › Runtime, opened by the link.
const SETTINGS = "/admin/settings?edit=rivian_upstream_paused";

function byId(cs: Check[], id: string): Check {
  return cs.find((c) => c.id === id)!;
}

export function statusRows(x: StatusInputs): StatusRow[] {
  const s = x.health;
  const cs = checks(s);
  const rows: StatusRow[] = [];

  // Rivian: the kill switch first (paused is the loudest thing on the page), then errors and breakers.
  const kill = byId(cs, "kill");
  const rivian = byId(cs, "rivian");
  if (kill.tone === "bad") {
    rows.push({ id: "rivian", tone: "bad", label: "Rivian", text: "Paused: the kill switch stops every Rivian call for every user", action: { label: "Resume…", to: SETTINGS } });
  } else {
    const r = s.rivian;
    const parts: string[] = [];
    if (r.status !== "ok") parts.push(r.reason || "unavailable");
    else {
      if (r.now) parts.push(`last 15 min: ${rivianNowLine(r.now)}`, ...rivianBreakerLines(r.now));
      else parts.push(rivian.detail);
      const calls = Math.round(Object.values(r.results ?? {}).reduce((a, n) => a + n, 0));
      parts.push(`${calls.toLocaleString()} calls in ${r.window || "24h"}`);
    }
    if (kill.tone === "unknown") parts.push("kill switch unreadable");
    rows.push({ id: "rivian", tone: worst(rivian.tone, kill.tone === "unknown" ? "unknown" : "ok"), label: "Rivian", text: parts.join(" · ") });
  }

  // Streaming: vehicles that should record and do, with how the pods share them.
  const veh = byId(cs, "vehicles");
  const podText = x.pods ? summaryLine(podSummary(x.pods)) : x.pods === null ? "pods unreadable" : "";
  const unheld = x.pods && x.pods.unheld > 0 ? `${plural(x.pods.unheld, "vehicle", "vehicles")} lost their pod in the last hour` : "";
  rows.push({
    id: "streaming",
    tone: worst(veh.tone, unheld ? "warn" : "ok", x.pods === null ? "unknown" : "ok"),
    label: "Streaming",
    text: [s.vehicles.status === "ok" ? `${s.vehicles.streaming} of ${s.vehicles.leased} leased vehicles wrote data in 10 min` : veh.detail, podText, unheld].filter(Boolean).join(" · "),
    action: { label: "Fleet", to: "/admin/fleet" },
  });

  // Database: disk and the last backup, one row.
  const disk = byId(cs, "disk");
  const backup = byId(cs, "backup");
  rows.push({
    id: "database",
    tone: worst(disk.tone, backup.tone),
    label: "Database",
    text: [s.disk.status === "ok" && s.disk.used_pct != null ? `disk ${s.disk.used_pct.toFixed(0)}% used` : `disk: ${disk.detail}`, s.backup.status === "ok" && s.backup.age_seconds != null ? `last backup ${formatAge(s.backup.age_seconds)} ago` : `backup: ${backup.detail}`].join(" · "),
    ...(x.grafana ? { action: { label: "Grafana ↗", href: x.grafana } } : {}),
  });

  if (x.failover !== undefined) {
    const b = x.failover;
    const tone: StatusTone = !b ? "unknown" : b.tone;
    rows.push({ id: "failover", tone, label: "Failover", text: b ? [b.text.replace(/^Failover: /, ""), b.problem, b.note].filter(Boolean).join(" · ") : "status unavailable", action: { label: "Open ↗", href: "/dr" } });
  }

  const alerts = byId(cs, "alerts");
  rows.push({
    id: "alerts",
    tone: alerts.tone,
    label: "Alerts",
    text: s.alerts.status !== "ok" ? alerts.detail : s.alerts.items.length === 0 ? "none firing" : s.alerts.items.map((a) => `${a.name} (${a.severity})`).join(", "),
    ...(x.grafana && s.alerts.items.length > 0 ? { action: { label: "Grafana ↗", href: x.grafana } } : {}),
  });

  if (x.errors !== undefined || x.idpFailures !== undefined) {
    const parts: string[] = [];
    let open = 0;
    let unread = false;
    if (x.errors === null) unread = true;
    else if (x.errors) {
      for (const k of x.errors.kinds) {
        if (k.count <= 0) continue;
        open += k.count;
        parts.push(`${k.count} ${PROBLEM_WORD[k.kind] ?? k.kind.replace(/_/g, " ")}`);
      }
    }
    if (x.idpFailures === null) unread = true;
    else if (x.idpFailures) {
      open += x.idpFailures;
      parts.push(`${x.idpFailures} sign-in ${x.idpFailures === 1 ? "removal" : "removals"} failed`);
    }
    if (unread) parts.push("some could not be read");
    rows.push({
      id: "problems",
      tone: open > 0 ? "warn" : unread ? "unknown" : "ok",
      label: "Problems",
      text: parts.length ? parts.join(" · ") : "none open",
      action: { label: "Problems", to: "/admin/problems" },
    });
  }

  if (x.signups !== undefined) {
    const g = x.signups;
    const cap = g && g.limit != null && g.used != null ? `${g.used} of ${g.limit} accounts` : "";
    const full = !!g && g.limit != null && g.used != null && g.used >= g.limit;
    rows.push({
      id: "signups",
      tone: !g ? "unknown" : worst(g.pending > 0 || full ? "warn" : "ok", g.capUnread ? "unknown" : "ok"),
      label: "Signups",
      text: !g ? "unavailable" : [g.pending > 0 ? `${g.pending} waiting` : "none waiting", cap, g.capUnread ? "the signup cap could not be read" : "", full ? "the cap is reached: new signups wait" : ""].filter(Boolean).join(" · "),
      action: { label: "Review", to: "/admin/signups" },
    });
  }
  return rows;
}

const PROBLEM_WORD: Record<string, string> = {
  reauth_needed: "need a Rivian sign-in",
  no_data: "streaming with no data",
  import_failed: "failed imports",
  receipts_failed: "receipts syncs failing",
  stuck_session: "stuck drives or charges",
};

// The status line: the worst row in words, with the one action that fits it. All OK reads "Everything is OK" with no
// button; rows that could not be read never read as OK.
export function statusLine(rows: StatusRow[], x: Pick<StatusInputs, "health" | "grafana" | "signups">): StatusLineView {
  const tone = worst(...rows.map((r) => r.tone));
  if (tone === "ok") return { tone, text: "Everything is OK" };
  const hits = rows.filter((r) => r.tone === tone);
  const first = hits[0];
  if (tone === "unknown") {
    return { tone, text: `Nothing wrong found, but ${hits.map((r) => r.label).join(", ")} could not be read`, detail: hits.map((r) => `${r.label}: ${r.text}`).join(" · ") };
  }
  const others = hits.length > 1 ? ` (and ${hits.slice(1).map((r) => r.label).join(", ")})` : "";
  switch (first.id) {
    case "rivian": {
      if (x.health.kill_switch.status === "ok" && x.health.kill_switch.paused) {
        return { tone, text: `Rivian calls are paused for every user${others}`, detail: "Nothing records until you resume them.", action: { label: "Resume Rivian calls…", to: SETTINGS } };
      }
      return {
        tone,
        text: `Rivian calls are failing${others}`,
        detail: `${first.text}. Pausing stops every Rivian call for every user until you resume.`,
        action: { label: "Pause Rivian calls…", to: SETTINGS },
        more: { label: "Problems", to: "/admin/problems" },
      };
    }
    case "streaming":
      return { tone, text: `Vehicles are not streaming${others}`, detail: first.text, action: { label: "Open Fleet", to: "/admin/fleet" } };
    case "database":
      return { tone, text: `The database needs a look${others}`, detail: first.text, ...(x.grafana ? { action: { label: "Open Grafana ↗", href: x.grafana } } : {}) };
    case "failover":
      return { tone, text: `Failover needs attention${others}`, detail: first.text, action: { label: "Open failover status ↗", href: "/dr" } };
    case "alerts":
      return { tone, text: `${first.text.split(", ").length === 1 ? "An alert is" : "Alerts are"} firing${others}`, detail: first.text, ...(x.grafana ? { action: { label: "Open Grafana ↗", href: x.grafana } } : {}) };
    case "problems":
      return { tone, text: `Open problems${others}`, detail: first.text, action: { label: "Open Problems", to: "/admin/problems" } };
    case "signups": {
      const waiting = !!x.signups && x.signups.pending > 0;
      return { tone, text: `${waiting ? "Signups are waiting" : "The signup cap is reached"}${others}`, detail: first.text, action: waiting ? { label: "Review signups", to: "/admin/signups" } : { label: "Change the cap", to: "/admin/settings?edit=signup_cap" } };
    }
    default:
      return { tone, text: `${first.label} needs a look${others}`, detail: first.text, ...(first.action ? { action: first.action } : {}) };
  }
}
