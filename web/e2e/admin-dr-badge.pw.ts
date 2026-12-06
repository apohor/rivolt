import { expect, test, type Page, type Route } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { stubApi, stubAdminUsers } from "./stub";
import { e2eNow } from "./clock";

// Admin Home's failover badge: on the admin host, Home reads /dr/status.json (the edge /dr page, same
// origin and Access policy) and shows ok, needs attention, or unavailable with a link to /dr. It never
// holds Home up, and on rivolt.dev (not admin-only) it doesn't ask at all.
const ok = { status: "ok" };
const HEALTH = {
  generated_at: new Date(e2eNow()).toISOString(), version: "0.36.21",
  alerts: { ...ok, items: [] }, kill_switch: { ...ok, paused: false },
  rivian: { ...ok, window: "24h", results: { success: 10 }, error_rate: 0, breaker_state: 0, breaker_trips: {}, rate_limited: {} },
  vehicles: { ...ok, leased: 1, streaming: 1 }, disk: { ...ok, used_pct: 30 }, backup: { ...ok, age_seconds: 3600 },
};
const STATUS = { status: "ok", lease_holder: "lab", lease_epoch: 4, writer: "lab", problems: [], at: new Date(e2eNow()).toISOString(), ready: null };

async function open(page: Page, dr: (r: Route) => Promise<void> | void, adminOnly = true) {
  let asked = 0;
  await stubApi(page);
  await page.route("**/api/config", (r) =>
    r.fulfill({ json: { features: { trip_planner_enabled: true, signup_enabled: true, admin_only: adminOnly }, tiles: { url: "", chargers_url: "" }, valhalla: { path: "" }, impersonation: { disabled: false } } }),
  );
  await page.route("**/api/ledger/enabled", (r) => r.fulfill({ status: 404, json: { error: "not found" } }));
  await page.route("**/api/admin/health-summary", (r) => r.fulfill({ json: HEALTH }));
  await stubAdminUsers(page, []);
  await page.route("**/dr/status.json", (r) => { asked++; return dr(r); });
  await page.goto("/admin");
  await expect(page.locator("[data-admin-home]")).toBeVisible();
  return () => asked;
}
const badge = (page: Page) => page.getByRole("status", { name: "Failover" });
async function axeClean(page: Page) {
  const res = await new AxeBuilder({ page }).include("[data-dr-badge]").withTags(["wcag2a", "wcag2aa"]).analyze();
  expect(res.violations.map((v) => v.id)).toEqual([]);
}

test("ok: the writer and the lease, in green, with a link to /dr", async ({ page }) => {
  await open(page, (r) => r.fulfill({ json: STATUS }));
  await expect(badge(page)).toHaveAttribute("data-dr-badge", "ok");
  await expect(badge(page)).toContainText("Failover: ok, lab writes, lease lab (epoch 4)");
  await expect(badge(page).getByRole("link", { name: "Failover status page" })).toHaveAttribute("href", "/dr");
  await expect(badge(page).locator("[data-dr-ready]")).toHaveCount(0);
  await axeClean(page);
});

test("ready take is a quiet note on an ok badge, not an alert", async ({ page }) => {
  await open(page, (r) => r.fulfill({ json: { ...STATUS, ready: "take" } }));
  await expect(badge(page)).toHaveAttribute("data-dr-badge", "ok");
  await expect(badge(page).locator("[data-dr-ready]")).toHaveText("take to cloud ready");
  await axeClean(page);
});

test("a status older than the Worker's 120 s limit is not ok", async ({ page }) => {
  await open(page, (r) => r.fulfill({ json: { ...STATUS, at: new Date(e2eNow() - 300_000).toISOString() } }));
  await expect(badge(page)).toHaveAttribute("data-dr-badge", "unknown");
  await expect(badge(page)).toContainText("Failover status unavailable");
  await expect(badge(page)).toContainText("the status is 300 s old");
});

test("attention: red, with the first problem", async ({ page }) => {
  await open(page, (r) => r.fulfill({ json: { ...STATUS, status: "attention", writer: "cloud", problems: ["lab report is 240 s old", "second"] } }));
  await expect(badge(page)).toHaveAttribute("data-dr-badge", "bad");
  await expect(badge(page)).toContainText("Failover: needs attention");
  await expect(badge(page)).toContainText("lab report is 240 s old");
  await expect(badge(page)).not.toContainText("second");
  await axeClean(page);
});

for (const [name, dr] of [
  ["a 403 from Access", (r: Route) => r.fulfill({ status: 403, body: "Forbidden" })],
  ["an HTML page (not deployed yet)", (r: Route) => r.fulfill({ status: 200, contentType: "text/html", body: "<html>not here</html>" })],
  ["a network failure", (r: Route) => r.abort()],
] as const) {
  test(`unavailable on ${name}, and Home still shows`, async ({ page }) => {
    await open(page, dr);
    await expect(badge(page)).toHaveAttribute("data-dr-badge", "unknown");
    await expect(badge(page)).toContainText("Failover status unavailable");
    await expect(badge(page).getByRole("link", { name: "Failover status page" })).toBeVisible();
    await expect(page.locator("[data-verdict]")).toBeVisible();
    await axeClean(page);
  });
}

test("Home doesn't wait for a slow status", async ({ page }) => {
  await open(page, async (r) => { await new Promise((res) => setTimeout(res, 3_000)); return r.fulfill({ json: STATUS }); });
  await expect(page.locator("[data-verdict]")).toBeVisible();
  await expect(badge(page)).toHaveCount(0);
  await expect(badge(page)).toContainText("Failover: ok", { timeout: 6_000 });
});

test("not on rivolt.dev: no badge and no request", async ({ page }) => {
  const asked = await open(page, (r) => r.fulfill({ json: STATUS }), false);
  await expect(page.locator("[data-verdict]")).toBeVisible();
  await page.waitForTimeout(300);
  await expect(badge(page)).toHaveCount(0);
  expect(asked()).toBe(0);
});
