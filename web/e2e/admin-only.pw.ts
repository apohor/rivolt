import fs from "node:fs";
import path from "node:path";
import { expect, test, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { stubApi, stubAdminUsers } from "./stub";
import { e2eNow } from "./clock";

// The admin site (features.admin_only): the new admin look is on without /api/ledger/enabled, the
// shell has no user navigation, no status pill and no user-side fetches, and every non-admin path
// goes to /admin. While viewing as a user, the user pages render as on rivolt.dev.
const SHOTS = path.join(process.cwd(), "e2e", "__screenshots__");
test.beforeAll(() => fs.mkdirSync(SHOTS, { recursive: true }));

const ok = { status: "ok" };
const HEALTH = {
  generated_at: new Date(e2eNow()).toISOString(), version: "0.36.21",
  alerts: { ...ok, items: [] }, kill_switch: { ...ok, paused: false },
  rivian: { ...ok, window: "24h", results: { success: 10 }, error_rate: 0, breaker_state: 0, breaker_trips: {}, rate_limited: {} },
  vehicles: { ...ok, leased: 1, streaming: 1 }, disk: { ...ok, used_pct: 30 }, backup: { ...ok, age_seconds: 3600 },
};

async function open(page: Page, o: { adminOnly?: boolean | "absent"; url?: string; impersonate?: boolean } = {}) {
  const { adminOnly = true, url = "/", impersonate = false } = o;
  const apiPaths: string[] = [];
  await stubApi(page);
  await page.route("**/api/config", (r) =>
    r.fulfill({ json: { features: { trip_planner_enabled: true, signup_enabled: true, ...(adminOnly === "absent" ? {} : { admin_only: adminOnly }) }, tiles: { url: "", chargers_url: "" }, valhalla: { path: "" }, impersonation: { disabled: false } } }),
  );
  // The admin site has none of this: it answers 404, and the test fails if the SPA asks.
  await page.route("**/api/ledger/enabled", (r) => r.fulfill({ status: 404, json: { error: "not found" } }));
  await page.route("**/api/admin/health-summary", (r) => r.fulfill({ json: HEALTH }));
  await stubAdminUsers(page, []);
  page.on("request", (r) => {
    const u = new URL(r.url());
    if (u.pathname.startsWith("/api/")) apiPaths.push(u.pathname);
  });
  if (impersonate) {
    await page.addInitScript(() => sessionStorage.setItem("rivolt.impersonate", JSON.stringify({ id: "22222222-2222-2222-2222-222222222222", email: "ann@example.com" })));
  }
  await page.goto(url);
  return apiPaths;
}

for (const theme of ["dark", "light"] as const) {
  for (const w of [390, 1280] as const) {
    test(`admin site: new look, no user shell, no user fetches · ${w}px · ${theme}`, async ({ browser }) => {
      const ctx = await browser.newContext({ viewport: { width: w, height: 900 }, colorScheme: theme });
      const page = await ctx.newPage();
      await page.addInitScript(([t]) => localStorage.setItem("rivolt.theme", t), [theme]);
      const apiPaths = await open(page);
      await expect(page).toHaveURL(/\/admin$/);
      await expect(page.locator("[data-admin-only-shell]")).toBeVisible();
      const nav = page.getByRole("navigation", { name: "Admin pages" });
      // The six pages: a sidebar from 768 px, a bottom bar (four pages and More) on a phone.
      await expect(nav.getByRole("link", { name: "Status", exact: true })).toHaveAttribute("aria-current", "page");
      if (w < 768) {
        await expect(nav.getByRole("link")).toHaveText(["Status", "Problems", "People", "Fleet"]);
        await nav.getByRole("button", { name: "More" }).click();
      } else {
        await expect(nav.getByRole("link", { name: /^(Status|Problems|People|Fleet|Settings|Audit)$/ })).toHaveText(["Status", "Problems", "People", "Fleet", "Settings", "Audit"]);
      }
      // The failover status page is its own edge page on this host: a link only, never an action here.
      await expect(nav.getByRole("link", { name: /Failover status/ })).toHaveAttribute("href", "/dr");
      if (w < 768) await page.keyboard.press("Escape");
      await expect(page.locator("[data-admin-status]")).toBeVisible();
      // No user navigation, no status pill, no footer links to pages that do not exist here.
      for (const name of ["Overview", "Live", "Drives", "Charges", "Plan", "Now", "Activity", "Money", "Truck"]) {
        await expect(page.getByRole("link", { name, exact: true }), name).toHaveCount(0);
      }
      // "Settings" is an admin page here, so check the driver app's Settings by where it points.
      await expect(page.locator('a[href="/settings"]')).toHaveCount(0);
      await expect(page.getByRole("navigation", { name: "Primary" })).toHaveCount(0);
      await expect(page.getByText("checking…")).toHaveCount(0);
      await expect(page.getByRole("button", { name: "Sign out" })).toBeVisible();
      expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1)).toBe(false);
      await page.waitForTimeout(500);
      // Only what the admin site answers: /api/admin, /api/auth, /api/health, /api/config.
      const bad = apiPaths.filter((p) => !/^\/api\/(admin\/|auth\/|health$|config$)/.test(p));
      expect(bad, bad.join("\n")).toEqual([]);
      expect(apiPaths).not.toContain("/api/ledger/enabled");
      const ax = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).analyze();
      const summary = ax.violations.map((x) => `${x.id}: ${x.nodes.slice(0, 3).map((n) => n.target.join(" ")).join(" | ")}`);
      expect(summary, summary.join("\n")).toEqual([]);
      await page.screenshot({ path: path.join(SHOTS, `admin-only-${w}-${theme}.png`), fullPage: true });
      await ctx.close();
    });
  }
}

test("every non-admin path goes to /admin; sign-in stays", async ({ page }) => {
  for (const p of ["/drives", "/settings", "/live", "/money", "/charges/5", "/trips/plan", "/truck", "/activity"]) {
    await page.goto("about:blank");
    await open(page, { url: p });
    await expect(page, p).toHaveURL(/\/admin$/);
  }
});

test("/login is still the login page on the admin site", async ({ page }) => {
  await open(page, { url: "/login" });
  await expect(page).toHaveURL(/\/login$/);
  await expect(page.locator("[data-admin-only-shell]")).toHaveCount(0);
});

test("viewing as a user: the user pages render as on rivolt.dev", async ({ page }) => {
  await open(page, { impersonate: true });
  await expect(page).toHaveURL(/\/$/); // not sent to /admin
  await expect(page.locator("[data-admin-only-shell]")).toHaveCount(0);
  await expect(page.getByText("Viewing as")).toBeVisible();
  await expect(page.getByRole("link", { name: /Activity/ }).first()).toBeVisible(); // the tab shell
});

test("without the flag (an older server, or rivolt.dev) nothing changes", async ({ page }) => {
  await open(page, { adminOnly: "absent" });
  await expect(page).toHaveURL(/\/$/);
  await expect(page.locator("[data-admin-only-shell]")).toHaveCount(0);
  await expect(page.getByRole("link", { name: /Activity/ }).first()).toBeVisible(); // the tab shell
});

test("a self-hosted install (no admin host): /admin opens in the admin frame, with a way back to the app", async ({ page }) => {
  await open(page, { adminOnly: "absent", url: "/admin" });
  await expect(page.locator("[data-admin-frame]")).toBeVisible();
  await expect(page.locator("[data-admin-only-shell]")).toHaveCount(0);
  await expect(page.locator("[data-admin-status]")).toBeVisible();
  // Not inside the driver app's tab shell, and no Failover link: /dr exists only on the admin host.
  await expect(page.getByRole("navigation", { name: "Primary" })).toHaveCount(0);
  await expect(page.getByRole("navigation", { name: "Admin pages" }).getByRole("link", { name: /Failover status/ })).toHaveCount(0);
  await page.getByRole("link", { name: "Back to Rivolt" }).click();
  await expect(page).toHaveURL(/\/$/);
  await expect(page.getByRole("link", { name: /Activity/ }).first()).toBeVisible();
});

// Back on the admin site while still viewing as a user: whoami answers as that user, so the page says Not
// authorized, and the view-as banner's Exit is the way out (not Sign out, which would end the admin's own session).
test("admin site: still viewing as a user on /admin, Exit is there and gets out", async ({ page }) => {
  await open(page, { url: "/admin" });
  await expect(page.locator("[data-admin-status]")).toBeVisible();
  await page.route("**/api/auth/me", (r) =>
    r.request().headers()["x-rivolt-impersonate"]
      ? r.fulfill({ json: { user_id: "22222222-2222-2222-2222-222222222222", username: "ann@example.com", role: "user" } })
      : r.fulfill({ json: { user_id: "u-sample", username: "sample@example.com", role: "admin" } }),
  );
  await page.route("**/api/admin/impersonation/stop", (r) => r.fulfill({ status: 204 }));
  // Set after load, not in an init script, which would set it again on the /admin page Exit goes to.
  await page.evaluate(() => sessionStorage.setItem("rivolt.impersonate", JSON.stringify({ id: "22222222-2222-2222-2222-222222222222", email: "ann@example.com" })));
  await page.goto("/admin/users/22222222-2222-2222-2222-222222222222");
  await expect(page.getByRole("heading", { name: "Not authorized" })).toBeVisible();
  await expect(page.getByText("Viewing as")).toBeVisible();
  await page.getByRole("button", { name: "Exit" }).click();
  await expect(page).toHaveURL(/\/admin$/);
  expect(await page.evaluate(() => sessionStorage.getItem("rivolt.impersonate"))).toBeNull();
  await expect(page.getByText("Viewing as")).toHaveCount(0);
  await expect(page.locator("[data-admin-status]")).toBeVisible();
});

// The admin site is always dark: the device in light mode and a stored light choice change nothing,
// and the pages shown while viewing as a user stay dark with it. The public app still follows the device.
test("admin site: dark with the OS in light mode and rivolt.theme=light", async ({ browser }) => {
  for (const w of [393, 1440]) {
    const ctx = await browser.newContext({ viewport: { width: w, height: 900 }, colorScheme: "light" });
    const page = await ctx.newPage();
    await page.addInitScript(() => {
      localStorage.setItem("rivolt.theme", "light");
      localStorage.setItem("rivolt.money_tab_enabled", "1");
    });
    await open(page);
    await expect(page.locator("[data-admin-status]")).toBeVisible();
    await expect(page.locator("html")).not.toHaveAttribute("data-theme", "light");
    expect(await page.locator("[data-admin-frame]").first().evaluate((el) => getComputedStyle(el).backgroundColor)).toBe("rgb(6, 8, 12)");
    await page.screenshot({ path: path.join(SHOTS, `admin-only-dark-on-light-device-${w}.png`) });
    await ctx.close();
  }
});

test("admin site, viewing as a user: still dark with the OS in light mode", async ({ browser }) => {
  const ctx = await browser.newContext({ colorScheme: "light" });
  const page = await ctx.newPage();
  await page.addInitScript(() => {
    localStorage.setItem("rivolt.theme", "light");
    localStorage.setItem("rivolt.money_tab_enabled", "1");
  });
  await open(page, { impersonate: true });
  await expect(page.getByText("Viewing as")).toBeVisible();
  await expect(page.locator("html")).not.toHaveAttribute("data-theme", "light");
  // No theme control on the admin site, view-as included (header switch and Settings > Appearance).
  await expect(page.locator("[data-theme-switch]")).toHaveCount(0);
  await expect(page.locator("[data-theme-cycle]")).toHaveCount(0);
  await ctx.close();
});

test("the public app (not the admin site) still follows the device theme", async ({ browser }) => {
  const ctx = await browser.newContext({ colorScheme: "light" });
  const page = await ctx.newPage();
  await page.addInitScript(() => localStorage.setItem("rivolt.money_tab_enabled", "1"));
  await open(page, { adminOnly: "absent" });
  await expect(page.getByRole("link", { name: /Activity/ }).first()).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  await ctx.close();
});
