import { describe, expect, it } from "vitest";
import { errorCount, sessionLabel, timelineText, timelineTone, userActivity, type TimelineItem } from "./adminUserActivity";
import { afterEach, vi } from "vitest";

const it_ = (kind: TimelineItem["kind"], detail?: Record<string, unknown>): TimelineItem => ({ at: "2026-12-06T10:00:00Z", key: "k", kind, detail });

describe("the admin user Timeline lines", () => {
  it.each([
    [it_("signup"), "Signed up"],
    [it_("reauth_needed"), "Rivian sign-in needed again"],
    [it_("sign_in", { client: "app", revoked: false }), "Signed in on the app"],
    [it_("sign_in", { client: "web", revoked: true }), "Signed in on the web (session since revoked)"],
    [it_("vehicle_added", { model: "R1S" }), "Vehicle added: R1S"],
    [it_("vehicle_added", { model: "" }), "Vehicle added"],
    [it_("drive", { minutes: 42 }), "Drive · 42 min"],
    [it_("drive", { minutes: 135 }), "Drive · 2 h 15 min"],
    [it_("drive", { minutes: null }), "Drive · in progress"],
    [it_("charge", { minutes: 90, kwh: 40.1, state: "charging_complete" }), "Charge · 1 h 30 min · 40.1 kWh · charging complete"],
    [it_("charge", { minutes: 5, kwh: 0, state: "" }), "Charge · 5 min"],
    [it_("import", { source: "electrafi", finished: true, drives: 3, charges: 1 }), "Import from electrafi · 3 drives, 1 charge"],
    [it_("import", { source: "teslafi", failed: true }), "Import from teslafi · failed"],
    [it_("import", { source: "electrafi", undone: true, finished: true }), "Import from electrafi · undone"],
    [it_("import", { source: "electrafi" }), "Import from electrafi · running"],
    [it_("admin", { action: "user.session_revoke", outcome: "ok" }), "Admin: Revoke a session"],
    [it_("admin", { action: "user.sync_rivian", outcome: "error" }), "Admin: Sync Rivian (error)"],
  ])("%j", (item, want) => {
    expect(timelineText(item)).toBe(want);
  });
  it("marks failures and admin actions", () => {
    expect(timelineTone(it_("reauth_needed"))).toBe("bad");
    expect(timelineTone(it_("import", { failed: true }))).toBe("bad");
    expect(timelineTone(it_("import", { failed: false }))).toBe("plain");
    expect(timelineTone(it_("admin", { action: "x" }))).toBe("admin");
    expect(timelineTone(it_("drive"))).toBe("plain");
  });
});

describe("the admin user Errors count", () => {
  it("counts the reauth gate, each failed import not undone, and a failing receipts sync", () => {
    expect(errorCount({ reauth: { needed: false }, failed_imports: [] })).toBe(0);
    expect(
      errorCount({
        reauth: { needed: true },
        failed_imports: [
          { id: "1", at: "", source: "s", error: "e", undone: false },
          { id: "2", at: "", source: "s", error: "e", undone: true },
        ],
        receipts: { last_attempt_at: "", last_error: "503" },
      }),
    ).toBe(3);
    expect(errorCount({ reauth: { needed: false }, failed_imports: [], receipts: { last_attempt_at: "", last_success_at: "x" } })).toBe(0);
  });
});

describe("the admin user sessions and requests", () => {
  afterEach(() => vi.restoreAllMocks());
  it("names a session the same in its row and its confirm", () => {
    expect(sessionLabel({ device: "Safari on Mac", client: "web" })).toBe("Safari on Mac");
    expect(sessionLabel({ client: "web" })).toBe("Web browser");
    expect(sessionLabel({ client: "app" })).toBe("App");
  });
  it("sends the Timeline cursor and the ids escaped", async () => {
    const f = vi.spyOn(globalThis, "fetch").mockImplementation(async () => new Response(JSON.stringify({ items: [], next_before: null })));
    await userActivity.timeline("u/1", "2026-01-01T00:00:00Z~admin~a+b&c#d%e");
    expect(String(f.mock.calls[0][0])).toBe("/api/admin/users/u%2F1/timeline?limit=50&before=2026-01-01T00%3A00%3A00Z~admin~a%2Bb%26c%23d%25e");
    await userActivity.revoke("u1", "s/2");
    expect(String(f.mock.calls[1][0])).toBe("/api/admin/users/u1/sessions/s%2F2/revoke");
  });
});
