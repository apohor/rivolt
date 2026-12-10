import fs from "node:fs";
import path from "node:path";
import { expect, test, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { stubApi, stubAdminUsers } from "./stub";
import { e2eNow } from "./clock";

// People › Signups: the status line (waiting, or the cap reached), the cap's usage with a link to change it on
// Settings › Runtime, and the queue. The kill switch and flags are edited on Settings › Runtime (admin-config.pw.ts).
const SHOTS = path.join(process.cwd(), "e2e", "__screenshots__");
test.beforeAll(() => fs.mkdirSync(SHOTS, { recursive: true }));

const H = 3_600_000;
const ago = (ms: number) => new Date(e2eNow() - ms).toISOString();
const ADMIN = { id: "u-sample", username: "sample@example.com", email: "sample@example.com", display_name: "Owner", role: "admin", disabled: false, created_at: ago(900 * H), vehicle_count: 1, drive_count: 1, import_count: 0, rivian_connected: true, needs_reauth: false };

type State = { cap: number; used: number };

async function open(page: Page, init: Partial<State> = {}) {
  const st: State = { cap: 25, used: 12, ...init };
  const calls: string[] = [];
  const reqs = [
    { id: "r1", email: "newbie@example.com", message: "I have an R1S", status: "pending", requested_at: ago(2 * H) },
    { id: "r2", email: "second@example.com", message: "", status: "pending", requested_at: ago(30 * H) },
    { id: "r3", email: "done@example.com", message: "", status: "approved", requested_at: ago(90 * H), signup_token: "t", token_used_at: ago(80 * H) },
  ];
  await stubApi(page);
  await stubAdminUsers(page, [ADMIN]);
  await page.route("**/api/admin/audit**", (r) => {
    const action = new URL(r.request().url()).searchParams.get("action");
    const at = { "flag.kill_switch": ago(5 * H), "flag.trip_planner": ago(50 * H), "flag.signup_cap": ago(26 * H) }[action ?? ""];
    return r.fulfill({ json: { items: at ? [{ id: 1, at, actor_user_id: ADMIN.id, action, target_type: "flag", target_id: "x", details: {}, ip: "1.2.3.4", outcome: "ok", status: 200 }] : [], next_before: null } });
  });
  await page.route("**/api/admin/signup-cap", (r) => {
    if (r.request().method() === "PUT") { const b = r.request().postDataJSON(); calls.push(`cap ${b.limit}`); st.cap = b.limit; }
    return r.fulfill({ json: { signup_cap: { limit: st.cap }, used: st.used } });
  });
  await page.route("**/api/admin/signup-requests**", (r) => {
    const status = new URL(r.request().url()).searchParams.get("status");
    return r.fulfill({ json: { requests: reqs.filter((x) => !status || x.status === status) } });
  });
  await page.route("**/api/admin/signup-requests/*/approve", (r) => {
    calls.push("approve"); return r.fulfill({ json: { request: reqs[0], link: "https://rivolt.dev/signup?token=abc", email_sent: false } });
  });
  await page.route("**/api/admin/signup-requests/*/reject", (r) => { calls.push("reject"); return r.fulfill({ json: { request: reqs[1] } }); });
  await page.goto("/admin/signups");
  await expect(page.locator("[data-admin-signups]")).toBeVisible();
  return calls;
}

async function clean(page: Page, name: string) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1)).toBe(false);
  const ax = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).analyze();
  const summary = ax.violations.map((x) => `${x.id}: ${x.nodes.slice(0, 3).map((n) => n.target.join(" ")).join(" | ")}`);
  expect(summary, summary.join("\n")).toEqual([]);
  await page.screenshot({ path: path.join(SHOTS, `${name}.png`), fullPage: true });
}

for (const theme of ["dark", "light"] as const) {
  for (const w of [390, 1280] as const) {
    test(`signups · ${w}px · ${theme}`, async ({ browser }) => {
      const ctx = await browser.newContext({ viewport: { width: w, height: 900 }, colorScheme: theme });
      const page = await ctx.newPage();
      await page.addInitScript(([t]) => localStorage.setItem("rivolt.theme", t), [theme]);
      await open(page);
      await expect(page.locator("[data-cap-usage]")).toContainText("12 / 25");
      await expect(page.getByText("13 seats left")).toBeVisible();
      await expect(page.getByRole("progressbar", { name: /signup cap/ })).toHaveAttribute("aria-valuenow", "12");
      await expect(page.locator("[data-status-line]").getByRole("heading")).toHaveText("2 signups are waiting");
      await expect(page.getByRole("button", { name: /^pending/ })).toContainText("2");
      await expect(page.locator("[data-signup-row]")).toHaveCount(2);
      await clean(page, `admin-signups-${w}-${theme}`);
      await ctx.close();
    });

  }
}

test("cap: full shows so, and the cap is changed on Settings, where its editor opens", async ({ page }) => {
  await open(page, { cap: 12, used: 12 });
  await expect(page.getByText("Full: new signups are blocked")).toBeVisible();
  await expect(page.getByLabel("New signup cap")).toHaveCount(0); // no second editor here
  const capLink = page.locator("#signups-cap").locator("..").getByRole("link", { name: "Change the cap" });
  await expect(capLink).toHaveAttribute("href", "/admin/settings?edit=signup_cap");
});

test("the line: nothing waiting with the cap reached offers Change the cap; nothing waiting and room is OK", async ({ page }) => {
  await open(page, { cap: 12, used: 12 });
  await page.route("**/api/admin/signup-requests**", (r) => r.fulfill({ json: { requests: [] } }));
  await page.reload();
  const line = page.locator("[data-status-line]");
  await expect(line).toHaveAttribute("data-status-line", "warn");
  await expect(line.getByRole("heading")).toHaveText("The signup cap is reached");
  await expect(line.getByRole("link", { name: "Change the cap" })).toHaveAttribute("href", "/admin/settings?edit=signup_cap");
  await page.route("**/api/admin/signup-cap", (r) => r.fulfill({ json: { signup_cap: { limit: 25 }, used: 12 } }));
  await page.reload();
  await expect(line).toHaveAttribute("data-status-line", "ok");
  await expect(line.getByRole("heading")).toHaveText("No signups waiting");
  await expect(line).toContainText("13 of 25 seats left.");
  await page.route("**/api/admin/signup-cap", (r) => r.fulfill({ status: 500, json: { error: "boom" } }));
  await page.reload();
  await expect(line).toHaveAttribute("data-status-line", "unknown");
  await expect(line.getByRole("heading")).toHaveText("Couldn't read the signup cap");
});

test("queue: approve shows the link, reject posts, filters switch", async ({ page }) => {
  const calls = await open(page);
  await page.getByRole("button", { name: "Approve newbie@example.com" }).click();
  await expect(page.getByRole("status").filter({ hasText: "Approved" })).toContainText("Approved newbie@example.com: email failed, copy the link below");
  await expect(page.getByText("https://rivolt.dev/signup?token=abc")).toBeVisible();
  await page.getByRole("button", { name: "Reject second@example.com" }).click();
  await expect.poll(() => calls).toEqual(["approve", "reject"]);
  await page.getByRole("button", { name: /^approved/ }).click();
  await expect(page.locator("[data-signup-row]")).toHaveCount(1);
  await expect(page.getByText("signed up")).toBeVisible();
});
