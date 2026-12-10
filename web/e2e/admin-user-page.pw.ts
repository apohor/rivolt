import fs from "node:fs";
import path from "node:path";
import { expect, test, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { stubApi, stubAdminUsers } from "./stub";
import { e2eNow } from "./clock";

// /admin/users (the list) and /admin/users/:id (one user, as a page): deep links, a working back
// button, the sections, and the actions with their confirms.
const SHOTS = path.join(process.cwd(), "e2e", "__screenshots__");
test.beforeAll(() => fs.mkdirSync(SHOTS, { recursive: true }));

const H = 3_600_000;
const D = 24 * H;
const ago = (ms: number) => new Date(e2eNow() - ms).toISOString();
const base = { disabled: false, vehicle_count: 1, drive_count: 4, import_count: 0, rivian_connected: true, needs_reauth: false };
const USERS = [
  { ...base, id: "a1", username: "owner@example.com", email: "owner@example.com", display_name: "Owner", role: "admin", created_at: ago(300 * D), last_seen_at: ago(60_000), last_data_at: ago(5 * 60_000), leased: true, receipts_opt_in: true },
  { ...base, id: "u2", username: "quiet@example.com", email: "quiet@example.com", display_name: "Quiet", role: "user", created_at: ago(30 * D), last_seen_at: ago(2 * D), last_data_at: ago(5 * H), leased: true, receipts_opt_in: false },
  { ...base, id: "u3", username: "reauth@example.com", email: "reauth@example.com", display_name: "Reauth", role: "user", needs_reauth: true, needs_reauth_at: ago(26 * H), created_at: ago(70 * D), last_seen_at: ago(9 * D), last_data_at: ago(26 * H), leased: false, receipts_opt_in: false },
  { ...base, id: "u4", username: "idle@example.com", email: "idle@example.com", display_name: "Idle", role: "user", vehicle_count: 0, rivian_connected: false, created_at: ago(105 * D), last_seen_at: null, last_data_at: null, leased: false, receipts_opt_in: false, purge_warned_at: ago(10 * D) },
];
const DETAIL = {
  onboarding_completed: true, updated_at: ago(H), rivian_session_at: ago(3 * H), active_sessions: 2, drive_miles_total: 812, charge_count: 11, charge_kwh_total: 402,
  sample_count: 12345, oldest_sample_at: ago(60 * D), newest_sample_at: ago(5 * H), needs_reauth_reason: "Rivian rejected the stored session",
  vehicles: [{ id: "v1", rivian_vehicle_id: "01-1", vin: "7FCTGAAA1PN000001", display_name: "Quiet's R1S", model: "R1S", model_year: 2024, pack_kwh: 135, drive_count: 4, charge_count: 2, last_sample_at: ago(5 * H), power_state: "ready", charging: true, driving: false }],
  signup_request: { requested_at: ago(31 * D), decided_at: ago(30 * D), status: "approved", message: "I have an R1S" },
};

async function open(page: Page, url: string, setup?: (page: Page, calls: string[]) => Promise<void>) {
  const calls: string[] = [];
  await stubApi(page);
  await stubAdminUsers(page, USERS);
  await page.route("**/api/admin/users/*", (r) => {
    const id = new URL(r.request().url()).pathname.split("/").pop();
    if (r.request().method() === "DELETE") { calls.push(`delete ${id}`); return r.fulfill({ json: { ok: true, idp: "ok" } }); }
    const u = USERS.find((x) => x.id === id);
    return u ? r.fulfill({ json: { ...u, ...DETAIL } }) : r.fulfill({ status: 404, json: { error: "not found" } });
  });
  await page.route("**/api/admin/users/*/role", (r) => { calls.push(`role ${r.request().postData()}`); return r.fulfill({ json: { ok: true } }); });
  await page.route("**/api/admin/users/*/disabled", (r) => { calls.push(`disabled ${r.request().postData()}`); return r.fulfill({ json: { ok: true } }); });
  // The monitoring cards: errors, sessions (revocable), and the Timeline in two pages.
  await page.route("**/api/admin/users/*/errors", (r) =>
    r.fulfill({ json: { reauth: { needed: true, reason: "refresh token rejected", at: ago(26 * H) }, failed_imports: [{ id: "i1", at: ago(3 * D), source: "electrafi", error: "bad header", undone: false }], receipts: { last_attempt_at: ago(H), last_error: "upstream 503" } } }),
  );
  await page.route("**/api/admin/users/*/sessions", (r) =>
    r.fulfill({ json: { can_revoke: true, items: [{ id: "s1", client: "web", device: "Safari on Mac", created_at: ago(5 * D), last_seen_at: ago(H), expires_at: ago(-20 * D) }, { id: "s2", client: "app", created_at: ago(9 * D), last_seen_at: ago(2 * D), expires_at: ago(-20 * D) }] } }),
  );
  await page.route("**/api/admin/users/*/sessions/*/revoke", (r) => { calls.push(`revoke ${new URL(r.request().url()).pathname.split("/")[6]}`); return r.fulfill({ json: { revoked: true } }); });
  await page.route("**/api/admin/users/*/timeline**", (r) => {
    const before = new URL(r.request().url()).searchParams.get("before");
    if (!before) return r.fulfill({ json: { items: [
      { at: ago(2 * H), key: "00000000000000000001", kind: "admin", detail: { action: "user.sync_rivian", outcome: "ok" } },
      { at: ago(5 * H), key: "c1", kind: "charge", detail: { minutes: 95, kwh: 40.1, state: "charging_complete" } },
      { at: ago(26 * H), key: "u3", kind: "reauth_needed" },
    ], next_before: "2026-01-01T00:00:00Z~reauth_needed~a+b&c#d%e" } });
    calls.push(`timeline before ${before}`);
    return r.fulfill({ json: { items: [{ at: ago(30 * D), key: "u2", kind: "signup" }], next_before: null } });
  });
  await page.route("**/api/admin/audit**", (r) => r.fulfill({ json: { items: [{ id: 1, at: ago(2 * H), actor_user_id: "a1", action: "user.sync_rivian", target_type: "user", target_id: "u2", target_user_id: "u2", details: {}, ip: "1.2.3.4", outcome: "ok", status: 200 }], next_before: null } }));
  if (setup) await setup(page, calls); // registered last, so these routes win
  await page.goto(url);
  return calls;
}
const onPage = (page: Page, id: string) => page.locator(`[data-user-page=${id}]`);

for (const theme of ["dark", "light"] as const) {
  for (const w of [390, 1280] as const) {
    test(`user page · ${w}px · ${theme}`, async ({ browser }) => {
      const ctx = await browser.newContext({ viewport: { width: w, height: 900 }, colorScheme: theme });
      const page = await ctx.newPage();
      await page.addInitScript(([t]) => localStorage.setItem("rivolt.theme", t), [theme]);
      await open(page, "/admin/users/u2");
      const pg = onPage(page, "u2");
      await expect(pg.getByRole("heading", { name: "Quiet", level: 1 })).toBeVisible();
      await expect(pg).toContainText("quiet@example.com");
      // The page opens like the rest of the admin site: what is wrong, with the fix, then the rows.
      const line = pg.locator("[data-status-line]");
      await expect(line).toHaveAttribute("data-status-line", "bad");
      await expect(line.getByRole("heading")).toHaveText("Leased to a pod, but no data for 5 h");
      await expect(line.getByRole("button", { name: "Sync Rivian" })).toBeVisible();
      await expect(pg.locator("[data-row=recording]")).toHaveAttribute("data-tone", "bad");
      await expect(pg.locator("[data-row=rivian]")).toContainText("connected · session 3h ago");
      // The rest is in one Details block, closed until asked for.
      await expect(pg.getByText("User ID")).toBeHidden();
      await pg.locator("[data-user-details] > summary").click();
      await expect(pg.getByText("User ID")).toBeVisible();
      await expect(pg).toContainText("Connected · session 3h ago");
      await expect(pg.locator("[data-no-data-alert]")).toHaveText("Leased, no data 2h+");
      await expect(pg).toContainText("5h ago");
      await expect(pg).toContainText("Vehicles (1)");
      await expect(pg).toContainText("Quiet's R1S");
      await expect(pg.locator("[data-now=charging]")).toHaveText("charging now");
      await expect(pg.locator("[data-now=driving]")).toHaveCount(0);
      await expect(pg).not.toContainText("asleep");
      await expect(pg).toContainText("812 mi");
      await expect(pg.locator("[data-purge]")).toContainText("Not in scope");
      await expect(pg).toContainText("Signup origin");
      await expect(pg.locator("[data-user-audit]")).toContainText("Sync Rivian");
      await expect(page.getByRole("navigation", { name: "Admin pages" }).getByRole("link", { name: "People", exact: true })).toHaveAttribute("aria-current", "page");
      expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1)).toBe(false);
      const ax = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).analyze();
      const summary = ax.violations.map((x) => `${x.id}: ${x.nodes.slice(0, 3).map((n) => n.target.join(" ")).join(" | ")}`);
      expect(summary, summary.join("\n")).toEqual([]);
      await page.screenshot({ path: path.join(SHOTS, `admin-user-page-${w}-${theme}.png`), fullPage: true });
      await ctx.close();
    });
  }
}

test("1280: the list opens a user from the name link or anywhere on the row, and Back returns to the list", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const page = await ctx.newPage();
  await open(page, "/admin/users");
  await expect(page.locator("[data-admin-users]")).toBeVisible();
  await page.getByRole("link", { name: "Open Reauth" }).click();
  await expect(page).toHaveURL(/\/admin\/users\/u3$/);
  await expect(onPage(page, "u3")).toContainText("Needs re-auth, since 1d ago");
  await expect(onPage(page, "u3")).toContainText("Rivian rejected the stored session");
  await page.goBack();
  await expect(page).toHaveURL(/\/admin\/users$/);
  await page.locator("[data-user-row=u2]").locator("[data-col=rivian]").click(); // a plain cell
  await expect(page).toHaveURL(/\/admin\/users\/u2$/);
  await expect(onPage(page, "u2")).toBeVisible();
  await page.getByRole("link", { name: "← All users" }).click();
  await expect(page).toHaveURL(/\/admin\/users$/);
  await ctx.close();
});

test("390: tapping a card opens the user page; Back returns", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 800 }, hasTouch: true });
  const page = await ctx.newPage();
  await open(page, "/admin/users");
  await expect(page.locator("[data-users-head]")).toBeHidden(); // stacked rows on a phone
  await page.locator("[data-user-row=u4]").locator("[data-col=rivian]").tap();
  await expect(page).toHaveURL(/\/admin\/users\/u4$/);
  await expect(onPage(page, "u4").locator("[data-purge]")).toContainText("Purged in 15 days");
  await expect(onPage(page, "u4").locator("[data-purge]")).toContainText("A warning email was sent.");
  await page.goBack();
  await expect(page).toHaveURL(/\/admin\/users$/);
  await ctx.close();
});

test("asleep shows only on a vehicle a pod streams now, not on the account's other sleeping vehicle", async ({ page }) => {
  const truck = DETAIL.vehicles[0];
  await open(page, "/admin/users/u2", async (p) => {
    await p.route("**/api/admin/users/u2", (r) => r.fulfill({ json: { ...USERS.find((x) => x.id === "u2"), ...DETAIL, vehicles: [
      { ...truck, id: "va", display_name: "Alpha R1T", power_state: "sleep", charging: false, streaming: true },
      { ...truck, id: "vb", display_name: "Bravo R1S", power_state: "sleep", charging: false, streaming: false },
    ] } }));
  });
  const pg = onPage(page, "u2");
  await pg.locator("[data-user-details] > summary").click();
  await expect(pg.locator("li", { hasText: "Alpha R1T" }).locator("[data-now=asleep]")).toHaveText("asleep");
  await expect(pg.locator("li", { hasText: "Bravo R1S" })).toBeVisible();
  await expect(pg.locator("[data-now=asleep]")).toHaveCount(1);
});

test("an unknown user says so, with a way back", async ({ page }) => {
  await open(page, "/admin/users/nope");
  await expect(page.getByText("User not found")).toBeVisible();
  await page.getByRole("link", { name: "← All users" }).click();
  await expect(page).toHaveURL(/\/admin\/users$/);
});

test("the tabs: from a user page to Signups and back to Users, and People in the sidebar", async ({ page }) => {
  await open(page, "/admin/users/u2");
  const tabs = page.getByRole("navigation", { name: "People tabs" });
  await expect(tabs.getByRole("link", { name: "Users", exact: true })).toHaveAttribute("aria-current", "page");
  await tabs.getByRole("link", { name: "Signups", exact: true }).click();
  await expect(page).toHaveURL(/\/admin\/signups$/);
  await expect(page.getByRole("navigation", { name: "Admin pages" }).getByRole("link", { name: "People", exact: true })).toHaveAttribute("aria-current", "page");
  await tabs.getByRole("link", { name: "Users", exact: true }).click();
  await expect(page).toHaveURL(/\/admin\/users$/);
  await expect(page.locator("[data-admin-users]")).toBeVisible();
});

test("actions ask first: role, disable, then delete needs the typed email and returns to the list", async ({ page }) => {
  const calls = await open(page, "/admin/users/u2");
  const acts = page.locator("[data-user-actions]");
  await acts.getByRole("button", { name: /Promote to admin/ }).click();
  await expect(page.getByRole("alertdialog", { name: "Confirm" })).toContainText("Make Quiet an admin?");
  await page.getByRole("button", { name: "Back" }).click();
  expect(calls).toEqual([]);
  await acts.getByRole("button", { name: /Promote to admin/ }).click();
  await page.getByRole("button", { name: "Confirm" }).click();
  await expect.poll(() => calls).toEqual([`role {"role":"admin"}`]);
  await expect(page.getByRole("status").filter({ hasText: "quiet@example.com is now an admin." })).toBeVisible();
  await acts.getByRole("button", { name: /Disable account/ }).click();
  await expect(page.getByRole("alertdialog", { name: "Confirm" })).toContainText("Block Quiet from signing in?");
  await page.getByRole("button", { name: "Confirm" }).click();
  await expect.poll(() => calls.some((c) => c.startsWith("disabled"))).toBe(true);
  // Delete: the exact email, then back to the list.
  await acts.getByRole("button", { name: /Delete user/ }).click();
  const dlg = page.locator("[data-typed-confirm]");
  await expect(dlg.getByRole("button", { name: "Delete user" })).toBeDisabled();
  await dlg.getByLabel(/Type/).fill("quiet@example");
  await expect(dlg.getByRole("button", { name: "Delete user" })).toBeDisabled();
  await dlg.getByLabel(/Type/).fill("quiet@example.com");
  await dlg.getByRole("button", { name: "Delete user" }).click();
  await expect.poll(() => calls).toContain("delete u2");
  await expect(page).toHaveURL(/\/admin\/users$/);
});

test("the last admin can be neither demoted, disabled nor deleted", async ({ page }) => {
  await open(page, "/admin/users/a1");
  const acts = page.locator("[data-user-actions]");
  await expect(acts.getByRole("button", { name: /Demote to user/ })).toBeDisabled();
  await expect(acts.getByRole("button", { name: /Disable account/ })).toBeDisabled();
  await expect(acts.getByRole("button", { name: /Delete user/ })).toBeDisabled();
});


test("monitoring: errors, sessions revoke after a confirm, and the Timeline pages older", async ({ page }) => {
  const calls = await open(page, "/admin/users/u2");
  const errors = page.locator("[data-user-errors]");
  await expect(page.getByText("Errors (3)")).toBeVisible();
  await expect(errors.locator("[data-error=reauth]")).toContainText("Rivian needs a new sign-in, since 1d ago");
  await expect(errors.locator("[data-error=reauth]")).toContainText("refresh token rejected");
  await expect(errors.locator("[data-error=receipts]")).toContainText("Receipts sync failing (last try 1h ago, never succeeded)");
  await expect(errors.locator("[data-error=imports]")).toContainText("3d ago · electrafi");

  const sessions = page.locator("[data-user-sessions]");
  await expect(page.getByText("Sessions (2)")).toBeVisible();
  await expect(sessions.locator("[data-session=s1]")).toContainText("Safari on Mac");
  await expect(sessions.locator("[data-session=s2]")).toContainText("App");
  await sessions.locator("[data-session=s1]").getByRole("button", { name: "Revoke…" }).click();
  await expect(page.getByRole("alertdialog")).toContainText("Sign Quiet out of Safari on Mac?");
  await page.getByRole("button", { name: "Back" }).click();
  expect(calls.filter((c) => c.startsWith("revoke"))).toEqual([]);
  await sessions.locator("[data-session=s1]").getByRole("button", { name: "Revoke…" }).click();
  await page.getByRole("button", { name: "Revoke session" }).click();
  await expect.poll(() => calls.filter((c) => c.startsWith("revoke"))).toEqual(["revoke s1"]);

  const tl = page.locator("[data-user-timeline]");
  await expect(tl.locator("li")).toHaveText([/Admin: Sync Rivian/, /Charge · 1 h 35 min · 40.1 kWh · charging complete/, /Rivian sign-in needed again/]);
  await tl.getByRole("button", { name: "Load older" }).click();
  await expect(tl.locator("li").last()).toContainText("Signed up");
  expect(calls).toContain("timeline before 2026-01-01T00:00:00Z~reauth_needed~a+b&c#d%e"); // the cursor arrives exactly as sent
  await expect(tl.getByRole("button", { name: "Load older" })).toHaveCount(0);
});

const axe = async (page: Page) => {
  const ax = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).analyze();
  const summary = ax.violations.map((x) => `${x.id}: ${x.nodes.slice(0, 3).map((n) => n.target.join(" ")).join(" | ")}`);
  expect(summary, summary.join("\n")).toEqual([]);
};

test("revoke: a double click posts once, other buttons wait, then a status line takes focus and the list refreshes", async ({ page }) => {
  let revoked = false;
  const calls = await open(page, "/admin/users/u2", async (p, c) => {
    await p.route("**/api/admin/users/*/sessions/*/revoke", async (r) => {
      c.push("revoke");
      await new Promise((ok) => setTimeout(ok, 700));
      revoked = true;
      return r.fulfill({ json: { revoked: true } });
    });
    await p.route("**/api/admin/users/*/sessions", (r) =>
      r.fulfill({ json: { can_revoke: true, items: [
        ...(revoked ? [] : [{ id: "s1", client: "web", device: "Safari on Mac", created_at: ago(5 * D), last_seen_at: ago(H), expires_at: ago(-20 * D) }]),
        { id: "s2", client: "web", created_at: ago(9 * D), last_seen_at: ago(2 * D), expires_at: ago(-20 * D) },
      ] } }),
    );
  });
  const sessions = page.locator("[data-user-sessions]");
  await expect(sessions.locator("[data-session=s2]")).toContainText("Web browser");
  await sessions.locator("[data-session=s1]").getByRole("button", { name: "Revoke…" }).click();
  const dlg = page.getByRole("alertdialog", { name: "Sign Quiet out of Safari on Mac? They will need to sign in again there." });
  await expect(dlg).toBeFocused();
  await dlg.getByRole("button", { name: "Revoke session" }).dblclick();
  await expect(sessions.locator("[data-session=s2]").getByRole("button", { name: "Revoke…" })).toBeDisabled(); // while the first is in flight
  const done = sessions.getByRole("status");
  await expect(done).toHaveText("Signed Quiet out of Safari on Mac.");
  await expect(done).toBeFocused();
  expect(calls.filter((c) => c === "revoke")).toEqual(["revoke"]);
  await expect(sessions.locator("[data-session=s1]")).toHaveCount(0); // refreshed
  await expect(page.getByText("Sessions (1)")).toBeVisible();
});

test("revoke: Back returns focus to the row's button; a refused revoke says so, never 'signed out', and clears on the next try", async ({ page }) => {
  await open(page, "/admin/users/u2", async (p) => {
    await p.route("**/api/admin/users/*/sessions/*/revoke", (r) => r.fulfill({ status: 404, json: { error: "no such live session for this user" } }));
  });
  const sessions = page.locator("[data-user-sessions]");
  const btn = sessions.locator("[data-session=s2]").getByRole("button", { name: "Revoke…" });
  await btn.click();
  await expect(page.getByRole("alertdialog")).toContainText("Sign Quiet out of App?");
  await page.getByRole("button", { name: "Back" }).click();
  await expect(btn).toBeFocused();
  await btn.click();
  await page.getByRole("button", { name: "Revoke session" }).click();
  await expect(sessions.getByRole("alert")).toContainText("Couldn't revoke the session");
  await expect(sessions.getByRole("alert")).toContainText("no such live session");
  await expect(sessions.locator("[data-revoked]")).toHaveCount(0);
  await btn.click(); // a new try starts clean
  await expect(sessions.getByRole("alert")).toHaveCount(0);
});

test("the monitoring cards' error states say so, and pass axe", async ({ page }) => {
  await open(page, "/admin/users/u2", async (p) => {
    for (const path of ["errors", "sessions", "timeline**"]) await p.route(`**/api/admin/users/*/${path}`, (r) => r.fulfill({ status: 500, json: { error: "boom" } }));
  });
  await expect(page.locator("[data-user-errors]").getByRole("alert")).toContainText("Couldn't load the errors");
  await expect(page.locator("[data-user-sessions]").getByRole("alert")).toContainText("Couldn't load the sessions");
  await expect(page.locator("[data-user-timeline]").getByRole("alert")).toContainText("Couldn't load the timeline");
  await axe(page);
});

test("the monitoring cards' empty states, and pass axe; undone imports alone are not errors", async ({ page }) => {
  await open(page, "/admin/users/u2", async (p) => {
    await p.route("**/api/admin/users/*/errors", (r) => r.fulfill({ json: { reauth: { needed: false }, failed_imports: [{ id: "i9", at: ago(D), source: "teslafi", error: "bad row", undone: true }] } }));
    await p.route("**/api/admin/users/*/sessions", (r) => r.fulfill({ json: { can_revoke: true, items: [] } }));
    await p.route("**/api/admin/users/*/timeline**", (r) => r.fulfill({ json: { items: [], next_before: null } }));
  });
  await expect(page.locator("[data-errors-none]")).toHaveText("Nothing failing for this account right now; the failed imports below were undone.");
  await expect(page.getByRole("heading", { name: "Errors", exact: true })).toBeVisible();
  await expect(page.locator("[data-user-sessions]")).toContainText("No live sessions.");
  await expect(page.locator("[data-user-timeline]")).toContainText("Nothing recorded yet.");
  await axe(page);
});

test("390: server text is shown as text and long tokens never widen the page", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 900 } });
  const page = await ctx.newPage();
  const long = "x".repeat(400);
  await open(page, "/admin/users/u2", async (p) => {
    await p.route("**/api/admin/users/*/errors", (r) => r.fulfill({ json: {
      reauth: { needed: true, reason: `<b>bold</b>${long}`, at: ago(H) },
      failed_imports: [{ id: "i1", at: ago(D), source: "electrafi", error: `<img src=x onerror="window.__pwned=1">${long}`, undone: false }],
      receipts: { last_attempt_at: ago(H), last_error: long },
    } }));
    await p.route("**/api/admin/users/*/sessions", (r) => r.fulfill({ json: { can_revoke: true, items: [{ id: "s1", client: "web", device: long, created_at: ago(D), last_seen_at: ago(H), expires_at: ago(-D) }] } }));
    await p.route("**/api/admin/users/*/timeline**", (r) => r.fulfill({ json: { items: [{ at: ago(H), key: "v1", kind: "vehicle_added", detail: { model: long } }], next_before: null } }));
  });
  const errors = page.locator("[data-user-errors]");
  await expect(errors.locator("[data-error=reauth]")).toContainText("<b>bold</b>");
  await expect(errors.locator("b")).toHaveCount(0);
  await expect(errors.locator("[data-error=imports]")).toContainText('<img src=x onerror="window.__pwned=1">');
  await expect(errors.locator("img")).toHaveCount(0);
  expect(await page.evaluate(() => (window as unknown as { __pwned?: number }).__pwned)).toBeUndefined();
  await expect(page.locator("[data-user-timeline] li")).toHaveCount(1);
  expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1)).toBe(false);
  await ctx.close();
});

test("phone: a failed disable or delete says so next to its button, in view", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 393, height: 852 } });
  const page = await ctx.newPage();
  await open(page, "/admin/users/u2", async (p) => {
    await p.route("**/api/admin/users/*/disabled", (r) => r.fulfill({ status: 500, json: { error: "database unavailable" } }));
    await p.route("**/api/admin/users/u2", (r) => (r.request().method() === "DELETE" ? r.fulfill({ status: 500, json: { error: "database unavailable" } }) : r.fallback()));
  });
  const pg = onPage(page, "u2");
  const danger = pg.locator("[data-danger-zone]");
  await danger.getByRole("button", { name: "Disable account…" }).click();
  await danger.getByRole("alertdialog").getByRole("button", { name: "Confirm" }).click();
  const note = danger.locator("[data-action-note]");
  await expect(note).toContainText("Update failed: database unavailable");
  await expect(note).toBeInViewport();
  await expect(pg.locator("[data-status-line] ~ [data-action-note]")).toHaveCount(0); // not up at the top
  await danger.getByRole("button", { name: "Delete user…" }).click();
  await danger.locator("[data-typed-confirm] input").fill("quiet@example.com");
  await danger.getByRole("button", { name: "Delete user", exact: true }).click();
  await expect(note).toContainText("Delete failed: database unavailable");
  await expect(note).toBeInViewport();
  await ctx.close();
});

test("a failed read of the account is ?, never OK, even with the last read cached", async ({ page }) => {
  await open(page, "/admin/users/u2");
  const pg = onPage(page, "u2");
  const line = pg.locator("[data-status-line]");
  await expect(pg.locator("[data-row]").first()).toBeVisible();
  // The next read of the list fails: an action refreshes it.
  await page.route((u) => u.pathname === "/api/admin/users", (r) => r.fulfill({ status: 500, json: { error: "boom" } }));
  await pg.locator("[data-danger-zone]").getByRole("button", { name: "Disable account…" }).click();
  await pg.locator("[data-danger-zone]").getByRole("alertdialog").getByRole("button", { name: "Confirm" }).click();
  await expect(line).toHaveAttribute("data-status-line", "unknown");
  await expect(line.getByRole("heading")).toHaveText("Can't read this account");
  await expect(pg.getByRole("table", { name: "This account's health" })).toHaveCount(0);
  await expect(pg.getByText("Everything looks OK for this account")).toHaveCount(0);
});
