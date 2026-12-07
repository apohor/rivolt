import fs from "node:fs";
import path from "node:path";
import { expect, test, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { stubApi, stubAdminUsers } from "./stub";
import { e2eNow } from "./clock";

// The fleet pages: /admin/vehicles (filters in the URL, keyset Load more), /admin/activity (the last 24 h,
// Load older) and /admin/errors (counts, reasons, the accounts, and a link to the full users filter).
const SHOTS = path.join(process.cwd(), "e2e", "__screenshots__");
test.beforeAll(() => fs.mkdirSync(SHOTS, { recursive: true }));

const H = 3_600_000;
const ago = (ms: number) => new Date(e2eNow() - ms).toISOString();
const base = { disabled: false, vehicle_count: 1, drive_count: 4, import_count: 0, rivian_connected: true, needs_reauth: false, role: "user", created_at: ago(900 * H), last_seen_at: ago(H) };
const USERS = [
  { ...base, id: "a1", username: "owner@example.com", email: "owner@example.com", display_name: "Owner", role: "admin" },
  { ...base, id: "u2", username: "quiet@example.com", email: "quiet@example.com", display_name: "Quiet" },
  { ...base, id: "u3", username: "reauth@example.com", email: "reauth@example.com", display_name: "Reauth" },
];
const V = (rid: string, user: string, more: object) => ({ id: `id-${rid}`, rivian_id: rid, user_id: user, model: "R1S", model_year: 2025, created_at: ago(200 * H), streaming: false, open_charge: false, sleep_safe: false, quiet: false, ...more });
const PAGE1 = [
  V("v1", "a1", { last_data_at: ago(60_000), streaming: true, pod: "rivolt-api-7c9" }),
  V("v2", "u2", { last_data_at: ago(5 * H), streaming: true, pod: "rivolt-api-2b1", quiet: true }),
];
const PAGE2 = [V("v3", "u3", { model: "R1T", last_data_at: ago(26 * H), open_charge: true, sleep_safe: true })];

async function open(page: Page, url: string) {
  const calls: string[] = [];
  await stubApi(page);
  await stubAdminUsers(page, USERS);
  await page.route("**/api/admin/vehicles?**", (r) => {
    const u = new URL(r.request().url());
    const f = u.searchParams.get("filter");
    const after = u.searchParams.get("after");
    calls.push(`vehicles ${f}${after ? ` after ${after}` : ""}`);
    if (f === "quiet") return r.fulfill({ json: { vehicles: [PAGE1[1]] } });
    return r.fulfill({ json: after ? { vehicles: PAGE2 } : { vehicles: PAGE1, next: "c1" } });
  });
  await page.route("**/api/admin/fleet/activity**", (r) => {
    const before = new URL(r.request().url()).searchParams.get("before");
    if (before) {
      calls.push(`activity before ${before}`);
      return r.fulfill({ json: { window_hours: 24, next_before: null, items: [{ at: ago(20 * H), key: "s1", kind: "signup", user_id: "u3" }] } });
    }
    return r.fulfill({ json: { window_hours: 24, next_before: "2026-01-01T00:00:00Z~import~i1", items: [
      { at: ago(10 * 60_000), key: "c1", kind: "charge", user_id: "a1", detail: { minutes: 41, state: "charging_active" } },
      { at: ago(H), key: "d1", kind: "drive", user_id: "u2", detail: { minutes: 23 } },
      { at: ago(3 * H), key: "i1", kind: "import", user_id: "u3", detail: { source: "electrafi", failed: true } },
    ] } });
  });
  await page.route("**/api/admin/fleet/errors", (r) =>
    r.fulfill({ json: { sample: 20, import_window_hours: 168, no_data_after_hours: 2, kinds: [
      { kind: "reauth_needed", count: 31, user_ids: ["u3"], reasons: [{ reason: "refresh token rejected", count: 29 }, { reason: "", count: 2 }] },
      { kind: "no_data", count: 1, user_ids: ["u2"] },
      { kind: "import_failed", count: 0, user_ids: [] },
      { kind: "receipts_failed", count: 1, user_ids: ["a1"] },
    ] } }),
  );
  await page.goto(url);
  return calls;
}

for (const theme of ["dark", "light"] as const) {
  for (const w of [390, 1280] as const) {
    for (const [name, url, sel] of [["vehicles", "/admin/vehicles", "[data-admin-vehicles]"], ["activity", "/admin/activity", "[data-admin-activity]"], ["errors", "/admin/errors", "[data-admin-errors]"]] as const) {
      test(`fleet ${name} · ${w}px · ${theme}`, async ({ browser }) => {
        const ctx = await browser.newContext({ viewport: { width: w, height: 900 }, colorScheme: theme });
        const page = await ctx.newPage();
        await page.addInitScript(([t]) => localStorage.setItem("rivolt.theme", t), [theme]);
        await open(page, url);
        await expect(page.locator(sel)).toBeVisible();
        await expect(page.locator(sel).getByRole("link", { name: "Quiet" }).first()).toBeVisible(); // owner names, looked up by id
        expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1)).toBe(false);
        const ax = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).analyze();
        const summary = ax.violations.map((x) => `${x.id}: ${x.nodes.slice(0, 3).map((n) => n.target.join(" ")).join(" | ")}`);
        expect(summary, summary.join("\n")).toEqual([]);
        await page.screenshot({ path: path.join(SHOTS, `admin-fleet-${name}-${w}-${theme}.png`), fullPage: true });
        await ctx.close();
      });
    }
  }
}

test("vehicles: the row says who streams it and what is wrong, filters live in the URL, Load more follows the cursor", async ({ page }) => {
  const calls = await open(page, "/admin/vehicles");
  const list = page.locator("[data-admin-vehicles]");
  await expect(list.locator("[data-vehicle=v1]")).toContainText("streaming · rivolt-api-7c9");
  await expect(list.locator("[data-vehicle=v2]")).toContainText("no data 2h+");
  await list.getByRole("button", { name: "Load more" }).click();
  await expect(list.locator("[data-vehicle=v3]")).toContainText("R1T 2025");
  await expect(list.locator("[data-vehicle=v3]")).toContainText("charging");
  await expect(list.locator("[data-vehicle=v3]")).toContainText("sleep-safe");
  await expect(list.locator("[data-vehicle=v3]")).toContainText("not streaming");
  expect(calls).toEqual(["vehicles all", "vehicles all after c1"]);
  await expect(list.getByRole("button", { name: "Load more" })).toHaveCount(0);
  await list.getByRole("button", { name: "No data" }).click();
  await expect(page).toHaveURL(/\/admin\/vehicles\?f=quiet$/);
  await expect(list.locator("[data-vehicle]")).toHaveCount(1);
  await page.reload();
  await expect(list.getByRole("button", { name: "No data" })).toHaveAttribute("aria-pressed", "true");
  await list.getByRole("link", { name: "Quiet" }).click();
  await expect(page).toHaveURL(/\/admin\/users\/u2$/);
});

test("activity: newest first with owners, a failed import marked, Load older passes the cursor", async ({ page }) => {
  const calls = await open(page, "/admin/activity");
  const feed = page.locator("[data-admin-activity]");
  await expect(feed.locator("li")).toHaveText([/Charge · 41 min · charging active.*Owner/, /Drive · 23 min.*Quiet/, /Import from electrafi · failed.*Reauth/]);
  await expect(feed.locator("li[data-kind=import]")).toHaveClass(/border-rose-700/);
  await feed.getByRole("button", { name: "Load older" }).click();
  await expect(feed.locator("li").last()).toContainText("Signed up");
  expect(calls).toContain("activity before 2026-01-01T00:00:00Z~import~i1");
  await expect(feed.getByRole("button", { name: "Load older" })).toHaveCount(0);
});

test("errors: counts, reauth reasons, the accounts, and the full list in Users", async ({ page }) => {
  await open(page, "/admin/errors");
  const reauth = page.locator("[data-error-kind=reauth_needed]");
  await expect(page.getByText("Rivian sign-in needed (31)")).toBeVisible();
  await expect(reauth).toContainText("29× refresh token rejected");
  await expect(reauth).toContainText("2× no reason recorded");
  await expect(reauth).toContainText("1 of 31 shown.");
  await expect(page.locator("[data-error-kind=import_failed]")).toContainText("None.");
  await expect(page.locator("[data-error-kind=receipts_failed]").getByRole("link", { name: "Owner" })).toBeVisible();
  await reauth.getByRole("link", { name: "See all in Users" }).click();
  await expect(page).toHaveURL(/\/admin\/users\?f=reauth$/);
});

test("the sidebar reaches the fleet pages", async ({ page }) => {
  await open(page, "/admin");
  const nav = page.getByRole("navigation", { name: "Admin pages" });
  await nav.getByRole("link", { name: "Vehicles", exact: true }).click();
  await expect(page).toHaveURL(/\/admin\/vehicles$/);
  await nav.getByRole("link", { name: "Live activity", exact: true }).click();
  await expect(page).toHaveURL(/\/admin\/activity$/);
  await nav.getByRole("link", { name: "Errors", exact: true }).click();
  await expect(page).toHaveURL(/\/admin\/errors$/);
  await expect(page.locator("[data-admin-errors]")).toBeVisible();
});
