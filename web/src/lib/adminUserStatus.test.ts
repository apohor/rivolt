import { describe, expect, it } from "vitest";
import type { AdminUserRow } from "./api";
import { userLine, userRows } from "./adminUserStatus";

const NOW = Date.parse("2026-12-10T12:00:00Z");
const H = 3_600_000;
const at = (msAgo: number) => new Date(NOW - msAgo).toISOString();
const u = (more: Partial<AdminUserRow> = {}): AdminUserRow => ({
  id: "u1", username: "ann@example.com", email: "ann@example.com", role: "user", disabled: false, created_at: at(400 * 24 * H),
  vehicle_count: 1, drive_count: 4, import_count: 0, rivian_connected: true, needs_reauth: false, last_seen_at: at(H),
  last_data_at: at(10 * 60_000), leased: true, ...more,
});

describe("one user's status", () => {
  it("all well", () => {
    expect(userLine(u(), undefined, NOW)).toEqual({ tone: "ok", text: "Everything looks OK for this account", fix: null });
    expect(userRows(u(), undefined, NOW).map((r) => [r.id, r.tone])).toEqual([["rivian", "ok"], ["recording", "ok"], ["account", "ok"], ["purge", "ok"]]);
  });

  it("re-auth leads, with Refresh session", () => {
    const l = userLine(u({ needs_reauth: true, needs_reauth_at: at(24 * H), last_data_at: at(30 * H) }), undefined, NOW);
    expect(l).toMatchObject({ tone: "bad", text: "Rivian needs a new sign-in", fix: "refresh" });
    expect(l.detail).toContain("Since 1d ago.");
  });

  it("leased with no data for 2 h or more is the recorder's problem, with Sync", () => {
    const x = u({ last_data_at: at(5 * H) });
    expect(userLine(x, undefined, NOW)).toMatchObject({ tone: "bad", text: "Leased to a pod, but no data for 5 h", fix: "sync" });
    expect(userRows(x, undefined, NOW).find((r) => r.id === "recording")).toMatchObject({ tone: "bad", text: "leased to a pod · last data 5h ago · 1 vehicle" });
  });

  it("disabled, then a near purge, are looks with no fix here", () => {
    expect(userLine(u({ disabled: true }), undefined, NOW)).toMatchObject({ tone: "warn", text: "This account is disabled", fix: null });
    const never = u({ rivian_connected: false, vehicle_count: 0, last_data_at: null, leased: false, created_at: at(105 * 24 * H), purge_warned_at: at(H) });
    expect(userLine(never, undefined, NOW)).toMatchObject({ tone: "warn", text: "Purged in 15 days unless Rivian is connected", detail: "A warning email was sent." });
  });

  it("never connected, new: OK, said plainly", () => {
    const fresh = u({ rivian_connected: false, vehicle_count: 0, last_data_at: null, leased: false, created_at: at(2 * 24 * H) });
    expect(userLine(fresh, undefined, NOW)).toMatchObject({ tone: "ok", text: "Signed up; Rivian not connected yet" });
  });
});
