import fs from "node:fs";
import path from "node:path";
import { expect, test, type Page, type Route } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { stubApi, stubAdminUsers } from "./stub";
import { e2eNow } from "./clock";

// Admin Status (/admin): one status line that names the worst thing with the action that fits it, then the health
// rows, the Rivian detail and the recent admin actions. A part that could not be read is ?, never OK. On the admin
// host the failover state from /dr is a row here and a chip in the header of every page.
const SHOTS = path.join(process.cwd(), "e2e", "__screenshots__");
test.beforeAll(() => fs.mkdirSync(SHOTS, { recursive: true }));

const ok = { status: "ok" };
const iso = (msAgo: number) => new Date(e2eNow() - msAgo).toISOString();
const healthy = () => ({
  generated_at: iso(5_000), version: "0.36.20",
  alerts: { ...ok, items: [] as { name: string; severity: string; since: string }[] },
  kill_switch: { ...ok, paused: false },
  rivian: { ...ok, window: "24h", results: { success: 4120, rate_limited: 12, upstream_error: 8 }, error_rate: 0.005, breaker_state: 0, breaker_trips: {}, rate_limited: { rivian: 12 },
    now: { window: "15m", results: { success: 46 }, error_rate: 0, rate_limited: {}, breakers: [] as { pod: string; state: number }[] } as unknown },
  vehicles: { ...ok, leased: 7, streaming: 7 },
  disk: { ...ok, used_pct: 41.2 } as unknown,
  backup: { ...ok, age_seconds: 6 * 3600 },
} as Record<string, unknown> & { rivian: Record<string, unknown> });
const DR = { status: "ok", lease_holder: "lab", lease_epoch: 4, writer: "lab", problems: [] as string[], at: iso(3_000), ready: null };
const PODS = { seen_within_seconds: 120, moved_within_hours: 1, unheld: 0, pods: [
  { pod: "rivolt-api-7c9f-x2", seen_at: iso(10_000), draining: false, stale: false, vehicles: 4, accounts: 3, moved_in: 0, late: 0 },
  { pod: "rivolt-api-7c9f-k8", seen_at: iso(12_000), draining: false, stale: false, vehicles: 3, accounts: 3, moved_in: 0, late: 0 },
] };
const ERRORS_NONE = { sample: 20, import_window_hours: 168, no_data_after_hours: 2, stuck_after_minutes: 90, kinds: [] as unknown[] };
const AUDIT = { next_before: null, items: [
  { id: 7, at: iso(20 * 60_000), actor_user_id: "u1", action: "flag.sleep_safe_vehicles", target_type: "flag", target_id: "sleep_safe_vehicles", outcome: "ok", status: 200 },
  { id: 6, at: iso(2 * 3_600_000), actor_user_id: "u1", action: "signup_request.approve", target_type: "signup_request", target_id: "41", outcome: "ok", status: 200 },
] };

type Parts = { health?: unknown; dr?: (r: Route) => unknown; adminOnly?: boolean; errors?: unknown; idp?: unknown[]; pending?: number; cap?: { limit: number; used: number }; pods?: unknown; fail?: string[] };

async function open(page: Page, o: Parts = {}) {
  const asked = { dr: 0 };
  await stubApi(page);
  await stubAdminUsers(page, [{ id: "u1", username: "owner@example.com", email: "owner@example.com", display_name: "Owner", role: "admin" } as never]);
  await page.route("**/api/config", (r) =>
    r.fulfill({ json: { features: { trip_planner_enabled: true, signup_enabled: true, admin_only: o.adminOnly ?? true }, tiles: { url: "", chargers_url: "" }, valhalla: { path: "" }, impersonation: { disabled: false } } }),
  );
  await page.route("**/api/ledger/enabled", (r) => r.fulfill({ status: 404, json: { error: "not found" } }));
  const part = (p: string, body: unknown) => page.route(`**${p}`, (r) => (o.fail?.includes(p) ? r.fulfill({ status: 500, json: { error: "boom" } }) : r.fulfill({ json: body })));
  await part("/api/admin/health-summary", o.health ?? healthy());
  await part("/api/admin/fleet/errors", o.errors ?? ERRORS_NONE);
  await part("/api/admin/fleet/pods", o.pods ?? PODS);
  await part("/api/admin/idp-delete-failures", o.idp ?? []);
  await part("/api/admin/signup-requests?status=pending", { requests: Array.from({ length: o.pending ?? 0 }, (_, i) => ({ id: i + 1, email: `new${i}@example.com`, status: "pending", created_at: iso(3_600_000) })) });
  await part("/api/admin/signup-cap", { signup_cap: o.cap ? { limit: o.cap.limit } : { limit: 150 }, used: o.cap?.used ?? 120 });
  await part("/api/admin/audit?limit=8", AUDIT);
  await page.route("**/dr/status.json", (r) => { asked.dr++; return o.dr ? o.dr(r) : r.fulfill({ json: DR }); });
  await page.goto("/admin");
  await expect(page.locator("[data-admin-status]")).toBeVisible();
  return asked;
}

const line = (page: Page) => page.locator("[data-status-line]");
const row = (page: Page, id: string) => page.locator(`[data-row=${id}]`);

async function clean(page: Page, name: string) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1)).toBe(false);
  const ax = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).analyze();
  const summary = ax.violations.map((x) => `${x.id}: ${x.nodes.slice(0, 3).map((n) => n.target.join(" ")).join(" | ")}`);
  expect(summary, summary.join("\n")).toEqual([]);
  await page.screenshot({ path: path.join(SHOTS, `${name}.png`), fullPage: true });
}

for (const theme of ["dark", "light"] as const) {
  for (const w of [390, 1280] as const) {
    test(`status, all well · ${w}px · ${theme}`, async ({ browser }) => {
      const ctx = await browser.newContext({ viewport: { width: w, height: 900 }, colorScheme: theme });
      const page = await ctx.newPage();
      await page.addInitScript(([t]) => localStorage.setItem("rivolt.theme", t), [theme]);
      await open(page);
      await expect(page.getByRole("navigation", { name: "Admin pages" }).getByRole("link", { name: "Status", exact: true })).toHaveAttribute("aria-current", "page");
      await expect(line(page)).toHaveAttribute("data-status-line", "ok");
      await expect(line(page).getByRole("heading")).toHaveText("Everything is OK");
      await expect(line(page).getByRole("link")).toHaveCount(0); // nothing to do: no action
      await expect(line(page)).toContainText("Rivolt v0.36.20");
      await expect(page.locator("[data-row]")).toHaveCount(7);
      for (const id of ["rivian", "streaming", "database", "failover", "alerts", "problems", "signups"]) await expect(row(page, id), id).toHaveAttribute("data-tone", "ok");
      await expect(row(page, "streaming")).toContainText("7 of 7 leased vehicles wrote data in 10 min · 7 vehicles on 2 running pods, even split 4 each");
      await expect(row(page, "database")).toContainText("disk 41% used · last backup 6h ago");
      await expect(row(page, "failover")).toContainText("ok, lab writes, lease lab (epoch 4)");
      await expect(row(page, "signups")).toContainText("none waiting · 120 of 150 accounts");
      await expect(page.locator("[data-rivian-now]")).toContainText("46 calls · 0.0% errors · 0 held by our limiter");
      await expect(page.locator("[data-recent]")).toHaveCount(2);
      await expect(page.locator("[data-recent='7']")).toContainText("Owner");
      await expect(page.locator("[data-failover-chip]")).toHaveAttribute("data-failover-chip", "ok");
      await clean(page, `admin-status-ok-${w}-${theme}`);
      await ctx.close();
    });

    test(`status, trouble · ${w}px · ${theme}`, async ({ browser }) => {
      const ctx = await browser.newContext({ viewport: { width: w, height: 900 }, colorScheme: theme });
      const page = await ctx.newPage();
      await page.addInitScript(([t]) => localStorage.setItem("rivolt.theme", t), [theme]);
      const s = healthy();
      s.alerts = { ...ok, items: [{ name: "RivoltRivianErrorRateHigh", severity: "critical", since: iso(3 * 3_600_000) }] };
      s.rivian = { ...s.rivian, error_rate: 0.34, breaker_state: 2, breaker_trips: { rivian: 3 },
        now: { window: "15m", results: { success: 10, outage: 30 }, error_rate: 0.75, rate_limited: { poll: 4 }, breakers: [{ pod: "rivolt-api-7c9f-x2", state: 2 }] } };
      s.disk = { status: "unavailable", reason: "prometheus not configured" };
      await open(page, { health: s, pending: 2, idp: [{ id: "f1" }], errors: { ...ERRORS_NONE, kinds: [{ kind: "stuck_session", count: 2, user_ids: ["u1"] }] } });
      await expect(line(page)).toHaveAttribute("data-status-line", "bad");
      await expect(line(page).getByRole("heading")).toHaveText("Rivian calls are failing (and Alerts)");
      await expect(line(page)).toContainText("Pausing stops every Rivian call for every user until you resume.");
      await expect(line(page).getByRole("link", { name: "Pause Rivian calls…" })).toHaveAttribute("href", "/admin/settings?edit=rivian_upstream_paused");
      await expect(line(page).getByRole("link", { name: "Problems" })).toHaveAttribute("href", "/admin/problems");
      await expect(row(page, "rivian")).toContainText("Breaker open on rivolt-api-7c9f-x2");
      await expect(row(page, "database")).toHaveAttribute("data-tone", "unknown");
      await expect(row(page, "database")).toContainText("prometheus not configured");
      await expect(row(page, "problems")).toContainText("2 stuck drives or charges · 1 sign-in removal failed");
      await expect(row(page, "problems")).toHaveAttribute("data-tone", "warn");
      await expect(row(page, "signups")).toContainText("2 waiting");
      await expect(row(page, "alerts")).toContainText("RivoltRivianErrorRateHigh (critical)");
      await clean(page, `admin-status-bad-${w}-${theme}`);
      await ctx.close();
    });
  }
}

test("paused: the line says so and offers Resume, which opens Settings", async ({ page }) => {
  const s = healthy();
  s.kill_switch = { ...ok, paused: true };
  await open(page, { health: s });
  await expect(line(page).getByRole("heading")).toHaveText("Rivian calls are paused for every user");
  await line(page).getByRole("link", { name: "Resume Rivian calls…" }).click();
  await expect(page).toHaveURL(/\/admin\/settings\?edit=rivian_upstream_paused$/); // its editor, opened
});

test("signups waiting, all else well: a look, with Review", async ({ page }) => {
  await open(page, { pending: 3, cap: { limit: 150, used: 150 } });
  await expect(line(page)).toHaveAttribute("data-status-line", "warn");
  await expect(line(page).getByRole("heading")).toHaveText("Signups are waiting");
  await expect(row(page, "signups")).toContainText("3 waiting · 150 of 150 accounts · the cap is reached: new signups wait");
  await expect(line(page).getByRole("link", { name: "Review signups" })).toHaveAttribute("href", "/admin/signups");
});

test("a part that can't be read is ?, never OK, and the line says which", async ({ page }) => {
  const s = healthy();
  s.alerts = { status: "unavailable", reason: "alertmanager unreachable", items: [] };
  await open(page, { health: s, fail: ["/api/admin/fleet/errors"] });
  await expect(line(page)).toHaveAttribute("data-status-line", "unknown");
  await expect(line(page).getByRole("heading")).toHaveText("Nothing wrong found, but Alerts, Problems could not be read");
  await expect(row(page, "alerts")).toHaveAttribute("data-tone", "unknown");
  await expect(row(page, "alerts").locator("td").first()).toHaveText("?");
  await expect(row(page, "problems")).toContainText("some could not be read");
});

test("a failed summary says so and can be tried again", async ({ page }) => {
  await stubApi(page);
  await page.route("**/api/admin/health-summary", (r) => r.fulfill({ status: 500, json: { error: "boom" } }));
  await page.goto("/admin");
  await expect(line(page).getByRole("heading")).toHaveText("Can't read the health summary");
  await expect(line(page).getByRole("button", { name: "Try again" })).toBeVisible();
});

test("a summary that fails after a good read does not keep the old OK on screen", async ({ page }) => {
  await open(page);
  await expect(line(page).getByRole("heading")).toHaveText("Everything is OK");
  await page.route("**/api/admin/health-summary", (r) => r.fulfill({ status: 500, json: { error: "boom" } }));
  await line(page).getByRole("button", { name: "Refresh" }).click();
  await expect(line(page).getByRole("heading")).toHaveText("Can't read the health summary");
  await expect(line(page)).toHaveAttribute("data-status-line", "unknown");
  await expect(line(page)).toContainText("Last read");
  await expect(row(page, "rivian")).toHaveCount(0); // no row from the old read stays
});

test("an unreadable signup cap or pods list is ?, never OK", async ({ page }) => {
  await open(page, { fail: ["/api/admin/signup-cap", "/api/admin/fleet/pods"] });
  await expect(row(page, "signups")).toHaveAttribute("data-tone", "unknown");
  await expect(row(page, "signups")).toContainText("the signup cap could not be read");
  await expect(row(page, "streaming")).toHaveAttribute("data-tone", "unknown");
  await expect(line(page)).toHaveAttribute("data-status-line", "unknown");
});

test("rivian: with no last-15-minutes part the row and the detail show the day only", async ({ page }) => {
  const s = healthy();
  s.rivian = { ...s.rivian, now: undefined };
  await open(page, { health: s });
  await expect(line(page).getByRole("heading")).toHaveText("Everything is OK");
  await expect(page.locator("[data-rivian-now]")).toHaveCount(0);
  await expect(row(page, "rivian")).toContainText("0.5% errors · 4,140 calls in 24h");
});

// The failover row and the header chip read /dr/status.json (the edge page, same origin and Access policy).
test("failover attention: the row, the chip and the line say so, and point at /dr", async ({ page }) => {
  await open(page, { dr: (r) => r.fulfill({ json: { ...DR, status: "attention", writer: "cloud", problems: ["lab report is 240 s old", "second"] } }) });
  await expect(row(page, "failover")).toHaveAttribute("data-tone", "bad");
  await expect(row(page, "failover")).toContainText("needs attention · lab report is 240 s old");
  await expect(row(page, "failover")).not.toContainText("second");
  await expect(line(page).getByRole("heading")).toHaveText("Failover needs attention");
  await expect(line(page).getByRole("link", { name: "Open failover status ↗" })).toHaveAttribute("href", "/dr");
  await expect(page.locator("[data-failover-chip]")).toHaveAttribute("data-failover-chip", "bad");
  await expect(page.locator("[data-failover-chip]")).toHaveAttribute("href", "/dr");
});

test("failover: a status older than the Worker's 120 s limit is not ok", async ({ page }) => {
  await open(page, { dr: (r) => r.fulfill({ json: { ...DR, at: iso(300_000) } }) });
  await expect(row(page, "failover")).toHaveAttribute("data-tone", "unknown");
  await expect(row(page, "failover")).toContainText("the status is 300 s old");
  await expect(page.locator("[data-failover-chip]")).toHaveAttribute("data-failover-chip", "unknown");
});

for (const [name, dr] of [
  ["a 403 from Access", (r: Route) => r.fulfill({ status: 403, body: "Forbidden" })],
  ["an HTML page", (r: Route) => r.fulfill({ status: 200, contentType: "text/html", body: "<html>not here</html>" })],
  ["a network failure", (r: Route) => r.abort()],
] as const) {
  test(`failover unavailable on ${name}: ?, and the page still shows`, async ({ page }) => {
    await open(page, { dr });
    await expect(row(page, "failover")).toHaveAttribute("data-tone", "unknown");
    await expect(page.locator("[data-failover-chip]")).toHaveAttribute("data-failover-chip", "unknown");
    await expect(row(page, "streaming")).toBeVisible();
  });
}

test("a self-hosted install (no admin host): no failover row, no chip, no request", async ({ page }) => {
  const asked = await open(page, { adminOnly: false });
  await expect(line(page).getByRole("heading")).toHaveText("Everything is OK");
  await page.waitForTimeout(300);
  await expect(row(page, "failover")).toHaveCount(0);
  await expect(page.locator("[data-failover-chip]")).toHaveCount(0);
  expect(asked.dr).toBe(0);
});

test("People › Usage: the signup funnel by week is counts only, with old weeks' return as a dash", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 900 }, colorScheme: "dark" });
  const page = await ctx.newPage();
  const s = healthy();
  const monday = (daysAgo: number) => new Date(e2eNow() - daysAgo * 86_400_000).toISOString().slice(0, 10);
  s.engagement = {
    ...ok, active_7d: 5, active_28d: 9, connected_no_data: 1, first_data_7d: 2, first_data_28d: 5, median_seconds_to_first_data: 3600, emails_sent: {},
    funnel_weeks: [
      { week: monday(63), signups: 12, connected: 7, first_data: 5, day2_eligible: 12, returned_day2: 1 },
      { week: monday(14), signups: 10, connected: 6, first_data: 4, day2_eligible: 10, returned_day2: 4 },
      { week: monday(3), signups: 3, connected: 1, first_data: 1, day2_eligible: 0, returned_day2: 0 },
    ],
  };
  await open(page, { health: s });
  await expect(page.locator("[data-engagement]")).toHaveCount(0); // not on Status any more
  await page.goto("/admin/usage");
  await expect(page.getByRole("navigation", { name: "People tabs" }).getByRole("link", { name: "Usage" })).toHaveAttribute("aria-current", "page");
  const f = page.locator("[data-funnel]");
  const rows = f.locator("tbody tr");
  await expect(rows).toHaveCount(3);
  await expect(rows.nth(0).locator("td").nth(3)).toHaveText("—");
  await expect(rows.nth(1).locator("td").nth(3)).toHaveText("4 of 10 · 40%");
  await expect(rows.nth(1).locator("td").nth(1)).toHaveText("6 · 60%");
  await clean(page, "admin-usage-390");
  await ctx.close();
});
