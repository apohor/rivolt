import { describe, expect, it } from "vitest";
import type { HealthSummary } from "./adminHealth";
import { statusLine, statusRows, type StatusInputs } from "./adminStatus";

const ok = { status: "ok" as const };
const base = (): HealthSummary => ({
  generated_at: "2026-10-18T12:00:00Z", version: "0.36.20",
  alerts: { ...ok, items: [] },
  kill_switch: { ...ok, paused: false },
  rivian: { ...ok, window: "24h", results: { success: 1000 }, error_rate: 0.01, breaker_state: 0, breaker_trips: {}, rate_limited: {} },
  vehicles: { ...ok, leased: 5, streaming: 5 },
  disk: { ...ok, used_pct: 40 },
  backup: { ...ok, age_seconds: 5 * 3600 },
});
const all = (h = base()): StatusInputs => ({
  health: h,
  failover: { tone: "ok", text: "Failover: ok, lab writes, lease lab (epoch 4)" },
  errors: { kinds: [], sample: 20, import_window_hours: 168, no_data_after_hours: 2 },
  idpFailures: 0,
  pods: { pods: [], unheld: 0, seen_within_seconds: 120, moved_within_hours: 1 },
  signups: { pending: 0, used: 10, limit: 150 },
});
const view = (x: StatusInputs) => statusLine(statusRows(x), x);
const row = (x: StatusInputs, id: string) => statusRows(x).find((r) => r.id === id)!;

describe("admin status", () => {
  it("all well: Everything is OK, with no action", () => {
    expect(view(all())).toEqual({ tone: "ok", text: "Everything is OK" });
    expect(statusRows(all()).map((r) => r.id)).toEqual(["rivian", "streaming", "database", "failover", "alerts", "problems", "signups"]);
  });

  it("leaves out the parts not asked for (failover off the admin host), and a part not read is ?", () => {
    const x = all();
    delete x.failover;
    delete x.signups;
    expect(statusRows(x).map((r) => r.id)).not.toContain("failover");
    x.errors = null;
    expect(row(x, "problems")).toMatchObject({ tone: "unknown", text: "some could not be read" });
    expect(view(x)).toMatchObject({ tone: "unknown", text: "Nothing wrong found, but Problems could not be read" });
    x.failover = null;
    expect(row(x, "failover")).toMatchObject({ tone: "unknown", text: "status unavailable" });
  });

  it("a paused kill switch leads, with Resume", () => {
    const h = base();
    h.kill_switch.paused = true;
    const v = view(all(h));
    expect(v.tone).toBe("bad");
    expect(v.text).toBe("Rivian calls are paused for every user");
    expect(v.action).toEqual({ label: "Resume Rivian calls…", to: "/admin/settings?edit=rivian_upstream_paused" });
  });

  it("Rivian failing: Pause as the action, Problems as the second", () => {
    const h = base();
    h.rivian.error_rate = 0.4;
    const v = view(all(h));
    expect(v).toMatchObject({ tone: "bad", text: "Rivian calls are failing", action: { label: "Pause Rivian calls…" }, more: { to: "/admin/problems" } });
  });

  it("the worst row wins, and the others of the same weight are named", () => {
    const h = base();
    h.vehicles.streaming = 0; // bad
    h.alerts.items = [{ name: "DBDown", severity: "critical", since: "2026-10-18T11:00:00Z" }]; // bad
    const x = all(h);
    x.signups = { pending: 2 }; // only warn
    expect(view(x)).toMatchObject({ tone: "bad", text: "Vehicles are not streaming (and Alerts)", action: { to: "/admin/fleet" } });
  });

  it("problems count every open kind and the failed sign-in removals", () => {
    const x = all();
    x.errors = { kinds: [{ kind: "stuck_session", count: 2, user_ids: [] }, { kind: "reauth_needed", count: 0, user_ids: [] }, { kind: "something_new", count: 1, user_ids: [] }], sample: 20, import_window_hours: 168, no_data_after_hours: 2 };
    x.idpFailures = 1;
    expect(row(x, "problems")).toMatchObject({ tone: "warn", text: "2 stuck drives or charges · 1 something new · 1 sign-in removal failed" });
    expect(view(x)).toMatchObject({ tone: "warn", text: "Open problems", action: { label: "Open Problems" } });
  });

  it("signups: waiting or a full cap is a look", () => {
    const x = all();
    x.signups = { pending: 0, used: 150, limit: 150 };
    expect(row(x, "signups")).toMatchObject({ tone: "warn", text: "none waiting · 150 of 150 accounts · the cap is reached: new signups wait" });
    expect(view(x)).toMatchObject({ text: "The signup cap is reached", action: { label: "Change the cap", to: "/admin/settings?edit=signup_cap" } });
    x.signups = null;
    expect(row(x, "signups").tone).toBe("unknown");
  });

  it("signups: an unreadable cap is ?, never OK", () => {
    const x = all();
    x.signups = { pending: 0, capUnread: true };
    expect(row(x, "signups")).toMatchObject({ tone: "unknown", text: "none waiting · the signup cap could not be read" });
    x.signups = { pending: 1, capUnread: true };
    expect(row(x, "signups").tone).toBe("warn");
  });

  it("streaming: unreadable pods are ?, never OK", () => {
    const x = all();
    x.pods = null;
    expect(row(x, "streaming")).toMatchObject({ tone: "unknown" });
    expect(row(x, "streaming").text).toContain("pods unreadable");
  });

  it("streaming names the pods and the vehicles that lost theirs", () => {
    const x = all();
    x.pods = { pods: [{ pod: "a", seen_at: "2026-10-18T12:00:00Z", draining: false, stale: false, vehicles: 5, accounts: 4, moved_in: 0, late: 0 }], unheld: 2, seen_within_seconds: 120, moved_within_hours: 1 } as never;
    expect(row(x, "streaming")).toMatchObject({ tone: "warn", text: "5 of 5 leased vehicles wrote data in 10 min · 5 vehicles on 1 running pod · 2 vehicles lost their pod in the last hour" });
  });

  it("database: disk and backup in one row, the worse decides; Grafana when configured", () => {
    const h = base();
    h.backup.age_seconds = 30 * 3600;
    const x = { ...all(h), grafana: "https://grafana.example" };
    expect(row(x, "database")).toMatchObject({ tone: "warn", text: "disk 40% used · last backup 30h ago", action: { href: "https://grafana.example" } });
    expect(view(x)).toMatchObject({ text: "The database needs a look", action: { label: "Open Grafana ↗" } });
  });
});
