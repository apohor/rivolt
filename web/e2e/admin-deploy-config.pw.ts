import fs from "node:fs";
import path from "node:path";
import { expect, test, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { stubApi, stubAdminUsers } from "./stub";
import { e2eNow } from "./clock";

// /admin/config/deploy: what each server process started with, one card per deployment, what differs between them,
// and hidden settings shown only as set.
const SHOTS = path.join(process.cwd(), "e2e", "__screenshots__");
test.beforeAll(() => fs.mkdirSync(SHOTS, { recursive: true }));

const H = 3_600_000;
const ago = (ms: number) => new Date(e2eNow() - ms).toISOString();
const lab = [{ name: "RIVOLT_DB_MAX_CONNS", value: "12" }, { name: "RIVOLT_KEK" }, { name: "RIVOLT_SITE", value: "lab" }];
const REPORTS = [
  { pod: "rivolt-api-7c9", site: "lab", role: "api", version: "v1.6.0", admin_only: false, demo: false, started_at: ago(H), vars: lab },
  { pod: "rivolt-api-2b1", site: "lab", role: "api", version: "v1.6.0", admin_only: false, demo: false, started_at: ago(2 * H), vars: lab },
  { pod: "rivolt-api-c4d", site: "cloud", role: "api", version: "v1.6.0", admin_only: false, demo: false, started_at: ago(3 * H),
    vars: [{ name: "RIVOLT_DB_MAX_CONNS", value: "8" }, { name: "RIVOLT_KEK" }, { name: "RIVOLT_SITE", value: "cloud" }] },
];

async function open(page: Page, setup?: (page: Page, calls: string[]) => Promise<void>) {
  const calls: string[] = [];
  await stubApi(page);
  await stubAdminUsers(page, []);
  await page.route("**/api/admin/config/deploy", (r) => {
    calls.push("deploy");
    return r.fulfill({ json: { reports: REPORTS, keep_days: 7, max: 200 } });
  });
  if (setup) await setup(page, calls); // registered last, so these routes win
  await page.goto("/admin/config/deploy");
  return calls;
}

async function axe(page: Page) {
  const ax = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).analyze();
  const summary = ax.violations.map((x) => `${x.id}: ${x.nodes.slice(0, 3).map((n) => n.target.join(" ")).join(" | ")}`);
  expect(summary, summary.join("\n")).toEqual([]);
}

const overflows = (page: Page) => page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1);

for (const theme of ["dark", "light"] as const) {
  for (const w of [390, 1280] as const) {
    test(`deploy config · ${w}px · ${theme}`, async ({ browser }) => {
      const ctx = await browser.newContext({ viewport: { width: w, height: 900 }, colorScheme: theme });
      const page = await ctx.newPage();
      await page.addInitScript(([t]) => localStorage.setItem("rivolt.theme", t), [theme]);
      await open(page);
      await expect(page.locator("[data-deploy-group]")).toHaveCount(2);
      expect(await overflows(page)).toBe(false);
      await axe(page);
      await page.screenshot({ path: path.join(SHOTS, `admin-deploy-config-${w}-${theme}.png`), fullPage: true });
      await ctx.close();
    });
  }
}

test("one card per deployment, newest first, what differs marked, hidden settings only as set", async ({ page }) => {
  await open(page);
  await expect(page.getByRole("navigation", { name: "Admin pages" }).getByRole("link", { name: "Deploy config", exact: true })).toHaveAttribute("aria-current", "page");
  const groups = page.locator("[data-deploy-group]");
  await expect(page.getByRole("heading", { level: 2 })).toHaveText(["lab · api · v1.6.0", "cloud · api · v1.6.0"]);
  await expect(groups.nth(0)).toContainText("2 pods, last started 1h ago: rivolt-api-7c9, rivolt-api-2b1");
  await expect(groups.nth(1)).toContainText("1 pod, last started 3h ago: rivolt-api-c4d");
  await expect(page.locator("[data-deploy-differs]")).toHaveText("2 settings differ between the current deployments: RIVOLT_DB_MAX_CONNS, RIVOLT_SITE.");
  const labTable = page.getByRole("table", { name: "Settings, lab · api · v1.6.0" });
  await expect(labTable.locator("[data-var=RIVOLT_DB_MAX_CONNS]")).toContainText("differs");
  await expect(labTable.locator("[data-var=RIVOLT_DB_MAX_CONNS] td")).toHaveText("12");
  await expect(labTable.locator("[data-var=RIVOLT_KEK]")).not.toContainText("differs");
  await expect(labTable.locator("[data-var=RIVOLT_KEK] td")).toHaveText("set (value not shown)");
  await expect(page.getByText("Only the latest")).toHaveCount(0);
  await expect(page.getByText("An earlier release")).toHaveCount(0);
});

test("an earlier release is labelled, listed after the current ones, and never marked as differing", async ({ page }) => {
  await open(page, async (p) => {
    await p.route("**/api/admin/config/deploy", (r) => r.fulfill({ json: { keep_days: 7, max: 200, reports: [
      ...REPORTS.slice(0, 2),
      { ...REPORTS[0], pod: "rivolt-api-old", version: "v1.5.9", started_at: ago(30 * H), vars: [...lab, { name: "RIVOLT_RADAR", value: "1" }] },
    ] } }));
  });
  await expect(page.getByRole("heading", { level: 2 })).toHaveText(["lab · api · v1.6.0", "lab · api · v1.5.9 · earlier release"]);
  const old = page.locator("[data-deploy-group][data-current=false]");
  await expect(old).toContainText("An earlier release");
  await expect(old.locator("[data-var=RIVOLT_RADAR]")).not.toContainText("differs");
  await expect(page.locator("[data-deploy-differs]")).toHaveCount(0);
});

test("pods of one deployment that differ get distinct card and table names", async ({ page }) => {
  await open(page, async (p) => {
    await p.route("**/api/admin/config/deploy", (r) => r.fulfill({ json: { keep_days: 7, max: 200, reports: [
      REPORTS[0], { ...REPORTS[1], vars: [{ name: "RIVOLT_DB_MAX_CONNS", value: "9" }, ...lab.slice(1)] },
    ] } }));
  });
  await expect(page.getByRole("heading", { level: 2 })).toHaveText(["lab · api · v1.6.0 · 1 of 2", "lab · api · v1.6.0 · 2 of 2"]);
  await expect(page.getByRole("table", { name: "Settings, lab · api · v1.6.0 · 1 of 2" })).toHaveCount(1);
  await expect(page.getByRole("table", { name: "Settings, lab · api · v1.6.0 · 2 of 2" }).locator("[data-var=RIVOLT_DB_MAX_CONNS]")).toContainText("differs");
  await axe(page);
});

test("the window comes from the server", async ({ page }) => {
  await open(page, async (p) => {
    await p.route("**/api/admin/config/deploy", (r) => r.fulfill({ json: { reports: [], keep_days: 3, max: 200 } }));
  });
  await expect(page.locator("[data-admin-deploy]")).toContainText("in the last 3 days");
  await expect(page.locator("[data-admin-deploy]")).toContainText("No server has reported in the last 3 days.");
});

test("after an error, Refresh loads the page", async ({ page }) => {
  let fail = true;
  await open(page, async (p) => {
    await p.route("**/api/admin/config/deploy", (r) => (fail ? r.fulfill({ status: 500, json: { error: "boom" } }) : r.fulfill({ json: { reports: REPORTS, keep_days: 7, max: 200 } })));
  });
  await expect(page.locator("[data-admin-deploy]").getByRole("alert")).toBeVisible();
  fail = false;
  await page.getByRole("button", { name: "Refresh" }).click();
  await expect(page.locator("[data-deploy-group]")).toHaveCount(2);
  await expect(page.locator("[data-admin-deploy]").getByRole("alert")).toHaveCount(0);
});

for (const [name, url, ready] of [["deploy config", "/admin/config/deploy", "[data-deploy-group]"], ["live activity", "/admin/activity", "[data-admin-activity] li"]] as const) {
  test(`${name}: keyboard focus stays on Refresh while it reloads`, async ({ page }) => {
    await open(page, async (p) => {
      await p.route("**/api/admin/config/deploy", async (r) => {
        await new Promise((ok) => setTimeout(ok, 400));
        return r.fulfill({ json: { reports: REPORTS, keep_days: 7, max: 200 } });
      });
      await p.route("**/api/admin/fleet/activity**", async (r) => {
        await new Promise((ok) => setTimeout(ok, 400));
        return r.fulfill({ json: { window_hours: 24, next_before: null, items: [{ at: ago(H), key: "d1", kind: "drive", user_id: "u2", detail: { minutes: 23 } }] } });
      });
    });
    if (url !== "/admin/config/deploy") await page.goto(url);
    await expect(page.locator(ready).first()).toBeVisible();
    const btn = page.getByRole("button", { name: "Refresh" });
    await btn.focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("button", { name: "Refreshing…" })).toHaveAttribute("aria-disabled", "true");
    await expect(page.getByRole("button", { name: "Refreshing…" })).toBeFocused();
    await expect(page.getByRole("button", { name: "Refresh" })).toBeFocused();
  });
}

test("one deployment: nothing differs", async ({ page }) => {
  await open(page, async (p) => {
    await p.route("**/api/admin/config/deploy", (r) => r.fulfill({ json: { reports: REPORTS.slice(0, 2), keep_days: 7, max: 200 } }));
  });
  await expect(page.locator("[data-deploy-group]")).toHaveCount(1);
  await expect(page.locator("[data-deploy-differs]")).toHaveCount(0);
  await expect(page.getByText("differs", { exact: true })).toHaveCount(0);
});

test("empty and error states, and both pass axe", async ({ page }) => {
  await open(page, async (p) => {
    await p.route("**/api/admin/config/deploy", (r) => r.fulfill({ json: { reports: [], keep_days: 7, max: 200 } }));
  });
  await expect(page.locator("[data-admin-deploy]")).toContainText("No server has reported in the last 7 days.");
  await axe(page);
  await page.unrouteAll({ behavior: "ignoreErrors" });
  await open(page, async (p) => {
    await p.route("**/api/admin/config/deploy", (r) => r.fulfill({ status: 500, json: { error: "boom" } }));
  });
  await expect(page.locator("[data-admin-deploy]").getByRole("alert")).toContainText("Couldn't load the deploy config");
  await expect(page.locator("[data-deploy-group]")).toHaveCount(0);
  await axe(page);
});

test("the cap note shows when the server returned its maximum", async ({ page }) => {
  await open(page, async (p) => {
    await p.route("**/api/admin/config/deploy", (r) => r.fulfill({ json: { reports: REPORTS, keep_days: 7, max: 3 } }));
  });
  await expect(page.getByText("Only the latest 3 pods are listed.")).toBeVisible();
});

test("Refresh reloads once, even on a double click", async ({ page }) => {
  const calls = await open(page, async (p, c) => {
    await p.route("**/api/admin/config/deploy", async (r) => {
      c.push("deploy");
      await new Promise((ok) => setTimeout(ok, 400));
      return r.fulfill({ json: { reports: REPORTS, keep_days: 7, max: 200 } });
    });
  });
  await expect(page.locator("[data-deploy-group]")).toHaveCount(2);
  expect(calls).toHaveLength(1);
  await page.getByRole("button", { name: "Refresh" }).dblclick();
  await expect(page.getByRole("button", { name: "Refresh" })).toBeEnabled();
  expect(calls).toHaveLength(2);
});

test("390: server text is shown as text and long tokens never widen the page", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 900 } });
  const page = await ctx.newPage();
  const long = "x".repeat(200);
  await open(page, async (p) => {
    await p.route("**/api/admin/config/deploy", (r) => r.fulfill({ json: { reports: [{ ...REPORTS[0], pod: `<b>pod</b>${long}`, version: `<img src=x onerror="window.__pwned=1">`,
      vars: [{ name: `RIVOLT_${"Y".repeat(80)}`, value: long }, { name: "RIVOLT_Z", value: "" }, { name: "RIVOLT_<i>N</i>", value: "<u>v</u>" }, { name: "RIVOLT_NUL", value: null }] },
      { ...REPORTS[2], site: "s".repeat(120), version: "v".repeat(120) }], keep_days: 7, max: 200 } }));
  });
  const g = page.locator("[data-deploy-group]");
  await expect(g.first()).toContainText(`<b>pod</b>${long}`);
  await expect(g.locator("b")).toHaveCount(0);
  await expect(page.getByRole("heading", { level: 2 }).first()).toHaveText('lab · api · <img src=x onerror="window.__pwned=1">');
  await expect(page.locator("[data-admin-deploy] img")).toHaveCount(0);
  await expect(g.first().locator("[data-var=RIVOLT_Z] td")).toHaveText("empty");
  await expect(g.first().locator("[data-var=RIVOLT_NUL] td")).toHaveText("set (value not shown)");
  await expect(g.first()).toContainText("RIVOLT_<i>N</i>");
  await expect(g.first()).toContainText("<u>v</u>");
  await expect(page.locator("[data-admin-deploy] i, [data-admin-deploy] u")).toHaveCount(0);
  await expect(page.getByRole("heading", { level: 2 }).nth(1)).toContainText("s".repeat(120));
  expect(await page.evaluate(() => (window as unknown as { __pwned?: number }).__pwned)).toBeUndefined();
  expect(await overflows(page)).toBe(false);
  await expect(g.first()).toHaveClass(/min-w-0/);
  await expect(page.locator("[data-admin-deploy]")).toHaveClass(/min-w-0/);
  await expect(page.locator("[data-admin-deploy]")).toHaveClass(/\[overflow-wrap:anywhere\]/);
  await expect(g.first()).toHaveClass(/\[overflow-wrap:anywhere\]/);
  await ctx.close();
});
