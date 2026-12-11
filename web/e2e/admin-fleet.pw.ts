import fs from "node:fs";
import path from "node:path";
import { expect, test, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { stubApi, stubAdminUsers } from "./stub";
import { e2eNow } from "./clock";

// The fleet pages: /admin/fleet/vehicles (filters in the URL, keyset Load more), /admin/fleet/activity (the last 24 h,
// Load older) and /admin/problems (counts, reasons, the accounts, and a link to the full users filter).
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
const V = (rid: string, user: string, more: object) => ({ id: `id-${rid}`, rivian_id: rid, user_id: user, model: "R1S", model_year: 2025, created_at: ago(200 * H), streaming: false, open_charge: false, driving: false, sleep_safe: false, quiet: false, ...more });
const CUR = "a+b&c#d%e"; // a cursor with characters a URL must escape
const PAGE1 = [
  V("v1", "a1", { last_data_at: ago(60_000), streaming: true, pod: "rivolt-api-7c9", driving: true, power_state: "go" }),
  V("v2", "u2", { last_data_at: ago(5 * H), streaming: true, pod: "rivolt-preview-ingest-b57b79cbb-zgx66", quiet: true, power_state: "sleep" }),
];
const NOW = { streaming: 2, driving: 1, charging: 1, quiet: 1, quiet_after_hours: 2 };
const PAGE2 = [V("v3", "u3", { model: "R1T", last_data_at: ago(26 * H), open_charge: true, sleep_safe: true, power_state: "sleep" })];

const PODS = {
  seen_within_seconds: 120,
  moved_within_hours: 1,
  unheld: 2,
  pods: [
    { pod: "rivolt-api-7c9f6d8b5-x2kqz", generation: "7c9f6d8b5", started_at: ago(3 * H), seen_at: ago(5_000), draining: false, vehicles: 5, accounts: 4, moved_in: 2, late: 0 },
    { pod: "rivolt-api-7c9f6d8b5-k8wq1", generation: "7c9f6d8b5", started_at: ago(3 * H), seen_at: ago(9_000), draining: false, vehicles: 3, accounts: 3, moved_in: 0, late: 1 },
    { pod: "rivolt-api-5b2a1c9d7-old11", generation: "5b2a1c9d7", started_at: ago(30 * H), seen_at: ago(20_000), draining: true, vehicles: 0, accounts: 0, moved_in: 0, late: 0 },
  ],
};
const PODS_STALE = {
  ...PODS,
  pods: [...PODS.pods, { pod: "rivolt-api-5b2a1c9d7-gone2", generation: "5b2a1c9d7", started_at: ago(30 * H), seen_at: ago(10 * 60_000), draining: false, stale: true, vehicles: 1, accounts: 1, moved_in: 0, late: 0 }],
};

const okPart = { status: "ok" };
const HEALTH = {
  generated_at: ago(5_000), version: "0.36.20", alerts: { ...okPart, items: [] }, kill_switch: { ...okPart, paused: false },
  rivian: { ...okPart, window: "24h", results: { success: 10 }, error_rate: 0, breaker_state: 0, breaker_trips: {}, rate_limited: {} },
  vehicles: { ...okPart, leased: 1, streaming: 1 }, disk: { ...okPart, used_pct: 30 }, backup: { ...okPart, age_seconds: 3600 },
};

async function open(page: Page, url: string, setup?: (page: Page, calls: string[]) => Promise<void>) {
  const calls: string[] = [];
  await stubApi(page);
  await stubAdminUsers(page, USERS);
  await page.route("**/api/admin/vehicles?**", (r) => {
    const u = new URL(r.request().url());
    const f = u.searchParams.get("filter");
    const after = u.searchParams.get("after");
    calls.push(`vehicles ${f}${after ? ` after ${after}` : ""}`);
    if (f === "quiet") return r.fulfill({ json: { vehicles: [PAGE1[1]], now: NOW } });
    if (f === "driving") return r.fulfill({ json: { vehicles: [PAGE1[0]], now: NOW } });
    return r.fulfill({ json: after ? { vehicles: PAGE2 } : { vehicles: PAGE1, next: CUR, now: NOW } });
  });
  await page.route("**/api/admin/fleet/activity**", (r) => {
    const before = new URL(r.request().url()).searchParams.get("before");
    if (before) {
      calls.push(`activity before ${before}`);
      return r.fulfill({ json: { window_hours: 24, next_before: null, items: [{ at: ago(20 * H), key: "s1", kind: "signup", user_id: "u3" }] } });
    }
    calls.push("activity first");
    return r.fulfill({ json: { window_hours: 24, next_before: `2026-01-01T00:00:00Z~import~${CUR}`, items: [
      { at: ago(10 * 60_000), key: "c1", kind: "charge", user_id: "a1", detail: { minutes: 41, state: "charging_active" } },
      { at: ago(H), key: "d1", kind: "drive", user_id: "u2", detail: { minutes: 23 } },
      { at: ago(3 * H), key: "i1", kind: "import", user_id: "u3", detail: { source: "electrafi", failed: true } },
    ] } });
  });
  await page.route("**/api/admin/fleet/errors", (r) =>
    r.fulfill({ json: { sample: 20, import_window_hours: 168, no_data_after_hours: 2, stuck_after_minutes: 90, kinds: [
      { kind: "reauth_needed", count: 31, user_ids: ["u3"], reasons: [{ reason: "refresh token rejected", count: 29 }, { reason: "", count: 2 }] },
      { kind: "no_data", count: 1, user_ids: ["u2"] },
      { kind: "import_failed", count: 0, user_ids: [] },
      { kind: "receipts_failed", count: 1, user_ids: ["a1"] },
      { kind: "stuck_session", count: 2, user_ids: ["u2", "u3"] },
    ] } }),
  );
  await page.route("**/api/admin/fleet/pods", (r) => r.fulfill({ json: PODS }));
  // Problems also reads alerts, failed sign-in removals and unreadable settings: none here.
  await page.route("**/api/admin/health-summary", (r) => r.fulfill({ json: HEALTH }));
  // A preview-length version: the header chip ran past a 393 px screen with it (Dec 11).
  await page.route("**/api/health", (r) => r.fulfill({ json: { ok: true, version: "1.6.0-dev.2+sha-af34146", time: new Date().toISOString() } }));
  await page.route("**/api/admin/idp-delete-failures", (r) => r.fulfill({ json: [] }));
  await page.route("**/api/admin/config", (r) => r.fulfill({ json: { items: [], refresh_seconds: 10 } }));
  if (setup) await setup(page, calls); // registered last, so these routes win
  await page.goto(url);
  return calls;
}

for (const theme of ["dark", "light"] as const) {
  for (const w of [390, 1280] as const) {
    for (const [name, url, sel] of [["pods", "/admin/fleet", "[data-admin-pods]"], ["vehicles", "/admin/fleet/vehicles", "[data-admin-vehicles]"], ["activity", "/admin/fleet/activity", "[data-admin-activity]"], ["problems", "/admin/problems", "[data-admin-problems]"]] as const) {
      test(`fleet ${name} · ${w}px · ${theme}`, async ({ browser }) => {
        const ctx = await browser.newContext({ viewport: { width: w, height: 900 }, colorScheme: theme });
        const page = await ctx.newPage();
        await page.addInitScript(([t]) => localStorage.setItem("rivolt.theme", t), [theme]);
        await open(page, url);
        await expect(page.locator(sel)).toBeVisible();
        if (name === "pods") await expect(page.locator("[data-admin-pods] [data-pod]")).toHaveCount(3);
        else await expect(page.locator(sel).getByRole("link", { name: "Quiet" }).first()).toBeVisible(); // owner names, looked up by id
        expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1)).toBe(false);
        // No chip past its card's or the screen's right edge (a long pod name in a vehicle row, the header's version).
        const past = await page.evaluate(() =>
          [...document.querySelectorAll<HTMLElement>(".adm-chip")].filter((c) => {
            const r = c.getBoundingClientRect();
            const box = (c.closest(".adm-card") ?? document.documentElement).getBoundingClientRect();
            return r.width > 0 && r.right > Math.min(box.right, window.innerWidth) + 1;
          }).map((c) => c.textContent),
        );
        expect(past).toEqual([]);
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
  const calls = await open(page, "/admin/fleet/vehicles");
  const list = page.locator("[data-admin-vehicles]");
  await expect(list.locator("[data-vehicle=v1]")).toContainText("streaming · rivolt-api-7c9");
  await expect(list.locator("[data-vehicle=v2]")).toContainText("no data 2h+");
  await expect(list.locator("[data-fleet-now]")).toHaveText("Now: 2 streaming · 1 driving · 1 charging");
  await expect(list.locator("[data-vehicle=v1]")).toContainText("driving");
  await expect(list.locator("[data-vehicle=v1]")).not.toContainText("asleep");
  await expect(list.locator("[data-vehicle=v2]")).toContainText("asleep");
  await list.getByRole("button", { name: "Load more" }).click();
  await expect(list.locator("[data-vehicle=v3]")).toContainText("R1T 2025");
  await expect(list.locator("[data-vehicle=v3]")).not.toContainText("asleep"); // its last frame said sleep, but nobody streams it: unknown now
  await expect(list.locator("[data-vehicle=v3]")).toContainText("charging");
  await expect(list.locator("[data-vehicle=v3]")).toContainText("sleep-safe");
  await expect(list.locator("[data-vehicle=v3]")).toContainText("not streaming");
  expect(calls).toEqual(["vehicles all", `vehicles all after ${CUR}`]); // the cursor arrives exactly as sent
  await expect(list.getByRole("button", { name: "Load more" })).toHaveCount(0);
  await list.getByRole("button", { name: "No data" }).click();
  await expect(page).toHaveURL(/\/admin\/fleet\/vehicles\?f=quiet$/);
  await expect(list.locator("[data-vehicle]")).toHaveCount(1);
  await page.reload();
  await expect(list.getByRole("button", { name: "No data" })).toHaveAttribute("aria-pressed", "true");
  await list.getByRole("button", { name: "Driving" }).click();
  await expect(page).toHaveURL(/\/admin\/fleet\/vehicles\?f=driving$/);
  await expect(list.locator("[data-vehicle]")).toHaveCount(1);
  await expect(list.locator("[data-vehicle=v1]")).toBeVisible();
  await list.getByRole("button", { name: "No data" }).click();
  await list.getByRole("link", { name: "Quiet" }).click();
  await expect(page).toHaveURL(/\/admin\/users\/u2$/);
});

test("activity: newest first with owners, a failed import marked, Load older passes the cursor", async ({ page }) => {
  const calls = await open(page, "/admin/fleet/activity");
  const feed = page.locator("[data-admin-activity]");
  await expect(feed.locator("li")).toHaveText([/Charge · 41 min · charging active.*Owner/, /Drive · 23 min.*Quiet/, /Import from electrafi · failed.*Reauth/]);
  await expect(feed.locator("li[data-kind=import]")).toHaveAttribute("data-tone", "bad");
  await expect(feed.locator("[data-status-line]")).toHaveAttribute("data-status-line", "warn");
  await expect(feed.locator("[data-status-line]").getByRole("heading")).toHaveText("1 import failed in the last 24 h");
  await expect(feed.locator("[data-status-line]").getByRole("link", { name: "Open Problems" })).toHaveAttribute("href", "/admin/problems");
  await feed.getByRole("button", { name: "Load older" }).click();
  await expect(feed.locator("li").last()).toContainText("Signed up");
  expect(calls).toContain(`activity before 2026-01-01T00:00:00Z~import~${CUR}`);
  await expect(feed.getByRole("button", { name: "Load older" })).toHaveCount(0);
});

test("problems: counts, reauth reasons, the accounts, and the full list in Users", async ({ page }) => {
  await open(page, "/admin/problems");
  const reauth = page.locator("[data-error-kind=reauth_needed]");
  const title = (kind: string) => page.locator(`[data-row=kind-${kind}] th`);
  await expect(page.locator("[data-status-line]").getByRole("heading")).toHaveText("4 open problems");
  await expect(title("reauth_needed")).toHaveText("Rivian sign-in needed (31)");
  await expect(reauth).toContainText("29× refresh token rejected");
  await expect(reauth).toContainText("2× no reason recorded");
  await expect(reauth).toContainText("1 of 31 shown.");
  await expect(page.locator("[data-error-kind=import_failed]")).toContainText("None.");
  await expect(page.locator("[data-error-kind=receipts_failed]").getByRole("link", { name: "Owner" })).toBeVisible();
  const stuck = page.locator("[data-error-kind=stuck_session]");
  await expect(title("stuck_session")).toHaveText("Stuck drives or charges (2)");
  await expect(stuck).toContainText("not updated for 1 h 30 min or more");
  await expect(stuck.getByRole("link", { name: "Quiet" })).toBeVisible();
  await expect(page.locator("[data-row=kind-stuck_session]").getByRole("link", { name: "See all in Users" })).toHaveCount(0);
  await page.locator("[data-row=kind-reauth_needed]").getByRole("link", { name: "See all in Users" }).click();
  await expect(page).toHaveURL(/\/admin\/users\?f=reauth$/);
});

test("the sidebar and Fleet's tabs reach the fleet pages, and Problems", async ({ page }) => {
  await open(page, "/admin");
  const nav = page.getByRole("navigation", { name: "Admin pages" });
  await nav.getByRole("link", { name: "Fleet", exact: true }).click();
  await expect(page).toHaveURL(/\/admin\/fleet$/);
  await expect(page.locator("[data-admin-pods]")).toBeVisible();
  const tabs = page.getByRole("navigation", { name: "Fleet tabs" });
  await tabs.getByRole("link", { name: "Vehicles", exact: true }).click();
  await expect(page).toHaveURL(/\/admin\/fleet\/vehicles$/);
  await tabs.getByRole("link", { name: "Activity", exact: true }).click();
  await expect(page).toHaveURL(/\/admin\/fleet\/activity$/);
  await nav.getByRole("link", { name: "Problems", exact: true }).click();
  await expect(page).toHaveURL(/\/admin\/problems$/);
  await expect(page.locator("[data-admin-problems]")).toBeVisible();
});

const axe = async (page: Page) => {
  const ax = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).analyze();
  const summary = ax.violations.map((x) => `${x.id}: ${x.nodes.slice(0, 3).map((n) => n.target.join(" ")).join(" | ")}`);
  expect(summary, summary.join("\n")).toEqual([]);
};
const noSideScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1)).toBe(false);

test("the lists are named", async ({ page }) => {
  await open(page, "/admin/fleet/vehicles");
  await expect(page.getByRole("list", { name: "Vehicles" })).toBeVisible();
  await page.goto("/admin/fleet/activity");
  await expect(page.getByRole("list", { name: "Activity, newest first" })).toBeVisible();
  await page.goto("/admin/problems");
  await expect(page.locator("[data-error-kind=reauth_needed]").getByRole("list", { name: "Reasons" })).toBeVisible();
  await expect(page.locator("[data-error-kind=reauth_needed]").getByRole("list", { name: "Accounts" })).toBeVisible();
  await expect(page.locator("[data-error-kind=no_data]")).not.toContainText("shown"); // the whole list is on screen
});

test("each page's error state says so and passes axe", async ({ page }) => {
  await open(page, "/admin/fleet/vehicles", async (p) => {
    for (const u of ["**/api/admin/vehicles?**", "**/api/admin/fleet/activity**", "**/api/admin/fleet/errors"]) await p.route(u, (r) => r.fulfill({ status: 500, json: { error: "boom" } }));
  });
  for (const [url, sel, title] of [["/admin/fleet/vehicles", "[data-admin-vehicles]", "Couldn't read the vehicles"], ["/admin/fleet/activity", "[data-admin-activity]", "Couldn't load the activity"], ["/admin/problems", "[data-admin-problems]", "Couldn't read: fleet errors."]]) {
    await page.goto(url);
    const box = page.locator(sel).locator("[role=status], [role=alert]").filter({ hasText: title });
    await expect(box).toContainText(title);
    await expect(box).toContainText("boom");
    await axe(page);
  }
});

test("each page's empty state says so and passes axe", async ({ page }) => {
  await open(page, "/admin/fleet/vehicles", async (p) => {
    await p.route("**/api/admin/vehicles?**", (r) => r.fulfill({ json: { vehicles: [] } }));
    await p.route("**/api/admin/fleet/activity**", (r) => r.fulfill({ json: { window_hours: 24, next_before: null, items: [] } }));
    await p.route("**/api/admin/fleet/errors", (r) => r.fulfill({ json: { sample: 20, import_window_hours: 168, no_data_after_hours: 2, kinds: [{ kind: "reauth_needed", count: 0, user_ids: [] }, { kind: "import_failed", count: 0, user_ids: [] }] } }));
  });
  await expect(page.locator("[data-admin-vehicles]")).toContainText("No vehicles match.");
  await axe(page);
  await page.goto("/admin/fleet/activity");
  await expect(page.locator("[data-admin-activity]")).toContainText("Nothing in the last 24 h.");
  await axe(page);
  await page.goto("/admin/problems");
  await expect(page.locator("[data-error-kind=reauth_needed]")).toContainText("None.");
  await expect(page.locator("[data-error-kind=import_failed]")).toContainText("None.");
  await axe(page);
});

test("vehicles: a failed next page keeps the loaded rows and says so", async ({ page }) => {
  await open(page, "/admin/fleet/vehicles", async (p) => {
    await p.route("**/api/admin/vehicles?**", (r) =>
      new URL(r.request().url()).searchParams.get("after") ? r.fulfill({ status: 400, json: { error: "bad cursor" } }) : r.fulfill({ json: { vehicles: PAGE1, next: CUR } }),
    );
  });
  const list = page.locator("[data-admin-vehicles]");
  await list.getByRole("button", { name: "Load more" }).click();
  await expect(list.getByRole("alert")).toContainText("bad cursor");
  await expect(list.locator("[data-vehicle]")).toHaveCount(2);
});

test("activity: a failed Load older keeps the loaded items and says so", async ({ page }) => {
  await open(page, "/admin/fleet/activity", async (p) => {
    await p.route("**/api/admin/fleet/activity**", (r) =>
      new URL(r.request().url()).searchParams.get("before")
        ? r.fulfill({ status: 400, json: { error: "bad cursor" } })
        : r.fulfill({ json: { window_hours: 24, next_before: `2026-01-01T00:00:00Z~import~${CUR}`, items: [
            { at: ago(H), key: "d1", kind: "drive", user_id: "u2", detail: { minutes: 23 } },
            { at: ago(3 * H), key: "i1", kind: "import", user_id: "u3", detail: { source: "electrafi", failed: true } },
          ] } }),
    );
  });
  const feed = page.locator("[data-admin-activity]");
  await feed.getByRole("button", { name: "Load older" }).click();
  await expect(feed.getByRole("alert")).toContainText("bad cursor");
  await expect(feed.locator("li")).toHaveCount(2);
});

test("activity: Refresh reloads once, even on a double click", async ({ page }) => {
  const calls = await open(page, "/admin/fleet/activity", async (p, c) => {
    await p.route("**/api/admin/fleet/activity**", async (r) => {
      c.push("activity first");
      await new Promise((ok) => setTimeout(ok, 400));
      return r.fulfill({ json: { window_hours: 24, next_before: null, items: [{ at: ago(H), key: "d1", kind: "drive", user_id: "u2", detail: { minutes: 23 } }] } });
    });
  });
  await expect(page.locator("[data-admin-activity] li")).toHaveCount(1);
  expect(calls.filter((c) => c === "activity first")).toHaveLength(1);
  await page.getByRole("button", { name: "Refresh" }).dblclick();
  await expect(page.getByRole("button", { name: "Refresh" })).toBeEnabled();
  expect(calls.filter((c) => c === "activity first")).toHaveLength(2);
});

test("server text is shown as text", async ({ page }) => {
  await open(page, "/admin/problems", async (p) => {
    await p.route("**/api/admin/fleet/errors", (r) => r.fulfill({ json: { sample: 20, import_window_hours: 168, no_data_after_hours: 2, kinds: [{ kind: "reauth_needed", count: 1, user_ids: ["u3"], reasons: [{ reason: "<b>bold</b>", count: 1 }] }] } }));
    await p.route("**/api/admin/fleet/activity**", (r) => r.fulfill({ json: { window_hours: 24, next_before: null, items: [{ at: ago(H), key: "i1", kind: "import", user_id: "u3", detail: { source: '<img src=x onerror="window.__pwned=1">', failed: true } }] } }));
  });
  const reauth = page.locator("[data-error-kind=reauth_needed]");
  await expect(reauth).toContainText("1× <b>bold</b>");
  await expect(reauth.locator("b")).toHaveCount(0);
  await page.goto("/admin/fleet/activity");
  await expect(page.locator("[data-admin-activity] li")).toContainText('Import from <img src=x onerror="window.__pwned=1"> · failed');
  await expect(page.locator("[data-admin-activity] img")).toHaveCount(0);
  expect(await page.evaluate(() => (window as unknown as { __pwned?: number }).__pwned)).toBeUndefined();
});

test("390: long unbroken names and texts never widen the page", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 900 } });
  const page = await ctx.newPage();
  const long = "L".repeat(80);
  await open(page, "/admin/fleet/vehicles", async (p) => {
    await stubAdminUsers(p, USERS.map((u) => ({ ...u, display_name: `${u.display_name}${long}` })));
    await p.route("**/api/admin/fleet/errors", (r) => r.fulfill({ json: { sample: 20, import_window_hours: 168, no_data_after_hours: 2, kinds: [{ kind: "reauth_needed", count: 3, user_ids: ["u3", "u2"], reasons: [{ reason: long + long, count: 3 }] }] } }));
    await p.route("**/api/admin/fleet/activity**", (r) => r.fulfill({ json: { window_hours: 24, next_before: null, items: [{ at: ago(H), key: "i1", kind: "import", user_id: "u2", detail: { source: long, failed: true } }] } }));
    await p.route("**/api/admin/fleet/pods", (r) => r.fulfill({ json: { ...PODS, pods: PODS.pods.map((x) => ({ ...x, pod: x.pod + long, generation: long })) } }));
  });
  await expect(page.locator("[data-admin-vehicles] [data-vehicle]").first()).toContainText(long);
  await noSideScroll(page);
  await page.goto("/admin/fleet");
  await expect(page.locator("[data-admin-pods] [data-pod]").first()).toContainText(long);
  await noSideScroll(page);
  await page.goto("/admin/fleet/activity");
  await expect(page.locator("[data-admin-activity] li")).toContainText(long);
  await noSideScroll(page);
  await page.goto("/admin/problems");
  await expect(page.locator("[data-admin-problems]")).toContainText(long);
  await noSideScroll(page);
  await ctx.close();
});

test("vehicles: the line counts quiet vehicles and Show them filters to them; none quiet reads OK", async ({ page }) => {
  await open(page, "/admin/fleet/vehicles");
  const list = page.locator("[data-admin-vehicles]");
  const line = list.locator("[data-status-line]");
  await expect(line).toHaveAttribute("data-status-line", "warn");
  await expect(line.getByRole("heading")).toHaveText("1 streamed vehicle has sent no data for 2 h");
  await line.getByRole("button", { name: "Show them" }).click();
  await expect(page).toHaveURL(/f=quiet/);
  await expect(list.getByRole("button", { name: "No data" })).toHaveAttribute("aria-pressed", "true");
  await expect(line.getByRole("button", { name: "Show them" })).toHaveCount(0);
  await expect(list.locator("[data-vehicle=v2]")).toHaveAttribute("data-tone", "warn");
  // The count is the vehicles read's own (per vehicle, the No data filter's), not the accounts count Problems shows.
  await page.route("**/api/admin/vehicles?**", (r) => r.fulfill({ json: { vehicles: [PAGE1[0]], now: { ...NOW, quiet: 0 } } }));
  await page.goto("/admin/fleet/vehicles");
  await expect(line).toHaveAttribute("data-status-line", "ok");
  await expect(line.getByRole("heading")).toHaveText("Every streamed vehicle is sending data");
  // Nothing streaming is a look, as on Pods and Status, and offers no "Show them".
  await page.route("**/api/admin/vehicles?**", (r) =>
    r.fulfill({ json: { vehicles: [PAGE1[0]], now: { ...NOW, streaming: 0, driving: 0, charging: 0, quiet: 0 } } }),
  );
  await page.goto("/admin/fleet/vehicles");
  await expect(line).toHaveAttribute("data-status-line", "warn");
  await expect(line.getByRole("heading")).toHaveText("No vehicle is streaming");
  await expect(line.getByRole("button", { name: "Show them" })).toHaveCount(0);
  await axe(page);
});

test("vehicles: a failed reload shows no rows or counts from the last read", async ({ page }) => {
  await open(page, "/admin/fleet/vehicles");
  const list = page.locator("[data-admin-vehicles]");
  const line = list.locator("[data-status-line]");
  await expect(list.locator("[data-vehicle]")).toHaveCount(2);
  await expect(list.getByRole("button", { name: "Load more" })).toBeVisible();
  await page.route("**/api/admin/vehicles?**", (r) => r.fulfill({ status: 500, json: { error: "boom" } }));
  await list.getByRole("button", { name: "Charging" }).click(); // a new read that fails, with the last rows as placeholder
  await expect(line).toHaveAttribute("data-status-line", "unknown");
  await expect(line.getByRole("heading")).toHaveText("Couldn't read the vehicles");
  await expect(list.locator("[data-vehicle]")).toHaveCount(0);
  await expect(list.locator("[data-fleet-now]")).toHaveCount(0);
  // No Load more off the failed read: the old cursor would bring the last rows back as current.
  await expect(list.getByRole("button", { name: "Load more" })).toHaveCount(0);
});

test("activity: a failed Refresh is said as one, and shows nothing from the last read", async ({ page }) => {
  await open(page, "/admin/fleet/activity");
  const feed = page.locator("[data-admin-activity]");
  const line = feed.locator("[data-status-line]");
  await expect(line).toHaveAttribute("data-status-line", "warn");
  await expect(feed.getByRole("button", { name: "Load older" })).toBeVisible();
  await page.route("**/api/admin/fleet/activity**", (r) => r.fulfill({ status: 500, json: { error: "boom" } }));
  await line.getByRole("button", { name: "Refresh" }).click();
  await expect(line).toHaveAttribute("data-status-line", "unknown");
  await expect(line.getByRole("heading")).toHaveText("Couldn't refresh the activity");
  await expect(feed.locator("li")).toHaveCount(0);
  await expect(feed.locator("[data-load-failed]")).toHaveCount(0); // not worded as Load older
  // No Load older off the failed read: the old cursor would bring the last items back as current.
  await expect(feed.getByRole("button", { name: "Load older" })).toHaveCount(0);
});

test("phone: a failed Load more or Load older is said by its button, in view", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 393, height: 852 } });
  const page = await ctx.newPage();
  const many = Array.from({ length: 30 }, (_, i) => ({ ...PAGE1[0], id: `m${i}`, rivian_id: `m${i}` }));
  await open(page, "/admin/fleet/vehicles", async (p) => {
    await p.route("**/api/admin/vehicles?**", (r) =>
      new URL(r.request().url()).searchParams.get("after") ? r.fulfill({ status: 400, json: { error: "bad cursor" } }) : r.fulfill({ json: { vehicles: many, next: CUR, now: NOW } }),
    );
    await p.route("**/api/admin/fleet/activity**", (r) =>
      new URL(r.request().url()).searchParams.get("before")
        ? r.fulfill({ status: 400, json: { error: "bad cursor" } })
        : r.fulfill({ json: { window_hours: 24, next_before: `2026-01-01T00:00:00Z~import~${CUR}`, items: many.map((v, i) => ({ at: ago(H + i), key: `d${i}`, kind: "drive", user_id: "u2", detail: { minutes: 5 } })) } }),
    );
  });
  const list = page.locator("[data-admin-vehicles]");
  await list.getByRole("button", { name: "Load more" }).click();
  await expect(list.locator("[data-load-failed]")).toHaveText("Couldn't load more vehicles: bad cursor");
  await expect(list.locator("[data-load-failed]")).toBeInViewport();
  await expect(list.locator("[data-status-line]")).toHaveAttribute("data-status-line", "warn"); // page 1 is fine
  await page.goto("/admin/fleet/activity");
  const feed = page.locator("[data-admin-activity]");
  await feed.getByRole("button", { name: "Load older" }).click();
  await expect(feed.locator("[data-load-failed]")).toHaveText("Couldn't load older activity: bad cursor");
  await expect(feed.locator("[data-load-failed]")).toBeInViewport();
  await ctx.close();
});

test("vehicles: switching the filter shows it is loading", async ({ page }) => {
  await open(page, "/admin/fleet/vehicles", async (p) => {
    await p.route("**/api/admin/vehicles?**", async (r) => {
      if (new URL(r.request().url()).searchParams.get("filter") === "charging") await new Promise((ok) => setTimeout(ok, 800));
      return r.fulfill({ json: { vehicles: PAGE1 } });
    });
  });
  const list = page.locator("[data-admin-vehicles]");
  await expect(list.locator("[data-vehicle]")).toHaveCount(2);
  await list.getByRole("button", { name: "Charging" }).click();
  await expect(list.locator("[data-loading]")).toBeVisible();
  await expect(list.locator("[data-loading]")).toHaveCount(0);
});

test("pods: streaming by pod shows each pod's share against the even split, and the vehicles that lost their pod", async ({ page }) => {
  await open(page, "/admin/fleet");
  const card = page.locator("[data-admin-pods]");
  await expect(card.locator("[data-pods-summary]")).toHaveText("8 vehicles on 2 running pods, even split 4 each");
  await expect(card.getByRole("table", { name: "Pods" }).getByRole("row")).toHaveCount(3);
  await expect(card.locator("[data-status-line]")).toHaveAttribute("data-status-line", "bad");
  await expect(card.locator("[data-status-line]").getByRole("heading")).toHaveText("2 vehicles are not streamed");
  await card.locator("[data-status-line]").getByRole("link", { name: "Open Vehicles" }).click();
  await expect(page).toHaveURL(/\/admin\/fleet\/vehicles$/);
  await page.goBack();
  const first = card.locator("[data-pod=rivolt-api-7c9f6d8b5-x2kqz]");
  await expect(first).toContainText("5 vehicles · 4 accounts");
  await expect(first).toContainText("2 taken in the last hour");
  await expect(card.locator("[data-pod=rivolt-api-7c9f6d8b5-k8wq1]")).toContainText("1 lease renewed late");
  await expect(card.locator("[data-pod=rivolt-api-5b2a1c9d7-old11]")).toContainText("draining");
  await expect(card.locator("[data-pods-unheld]")).toHaveText("2 vehicles lost their pod in the last hour and are not streamed now.");
  await axe(page);
});

test("pods: a pod that stopped registering but still holds a vehicle is marked, and the summary counts it apart", async ({ page }) => {
  await open(page, "/admin/fleet", async (p) => {
    await p.route("**/api/admin/fleet/pods", (r) => r.fulfill({ json: PODS_STALE }));
  });
  const card = page.locator("[data-admin-pods]");
  await expect(card.locator("[data-pods-summary]")).toHaveText("9 vehicles: 8 on 2 running pods, 1 on draining, stale or unregistered pods; even split 5 each");
  await expect(card.locator("[data-pod=rivolt-api-5b2a1c9d7-gone2]")).toContainText("stopped registering, last seen 10m ago");
  await axe(page);
});

test("pods: with no pod streaming and nothing lost, the pods card says so; a failed read says so", async ({ page }) => {
  await open(page, "/admin/fleet", async (p) => {
    await p.route("**/api/admin/fleet/pods", (r) => r.fulfill({ json: { seen_within_seconds: 120, moved_within_hours: 1, unheld: 0, pods: [] } }));
  });
  const card = page.locator("[data-admin-pods]");
  await expect(card.locator("[data-status-line]").getByRole("heading")).toHaveText("No pod is streaming");
  await expect(card.locator("[data-pods-unheld]")).toHaveText("No vehicle lost its pod in the last hour.");
  await page.route("**/api/admin/fleet/pods", (r) => r.fulfill({ status: 500, json: { error: "boom" } }));
  await page.reload();
  await expect(card.locator("[data-status-line]")).toHaveAttribute("data-status-line", "unknown");
  await expect(card.locator("[data-status-line]").getByRole("heading")).toHaveText("Couldn't load the pods");
  await axe(page);
});
