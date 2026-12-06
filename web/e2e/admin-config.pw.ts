import { expect, test, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { stubApi, stubAdminUsers } from "./stub";
import { e2eNow } from "./clock";

// Admin > All settings (/admin/config): the registry with each setting's state as the running code
// reads it. An editable setting is changed in an editor, reviewed as before and after, and saved with
// the version that was read; a high-risk one needs its name typed; a change made meanwhile is a 409.
const H = 3_600_000;
const ago = (ms: number) => new Date(e2eNow() - ms).toISOString();
const mk = (id: string, name: string, role = "user") => ({ id, username: `${name.toLowerCase()}@example.com`, email: `${name.toLowerCase()}@example.com`, display_name: name, role, disabled: false, created_at: ago(900 * H), vehicle_count: 1, drive_count: 1, import_count: 0, rivian_connected: true, needs_reauth: false });
const U1 = "11111111-1111-1111-1111-111111111111", U2 = "22222222-2222-2222-2222-222222222222";
const USERS = [mk(U1, "Owner", "admin"), mk(U2, "Ann")];
// A version with microseconds, as Postgres keeps it: a JS Date would drop the last three digits.
const V = "2026-12-01T10:00:00.123456Z";

const base = { affects: "users", risk: "normal", editable: true, updated_by: U1, updated_at: V };
const ITEMS = () => [
  { name: "kill_switch", label: "Rivian kill switch", group: "Service", description: "Pauses every call to Rivian.", affects: "everyone", risk: "high", shape: "other", editable: false, edited_at: "/admin/config/flags", value: { paused: true }, updated_at: V },
  // Stored with a stray key: the code reads it as on for everyone.
  { ...base, name: "rivian_receipts", label: "Rivian charging receipts", group: "Features", description: "Syncs what Rivian billed.", shape: "audience", value: { all: true, note: "x" }, effective: { all: true }, warnings: ['json: unknown field "note"'] },
  { ...base, name: "dcfc_auto_network", label: "DC fast charge network detection", group: "Features", description: "Detects the network.", shape: "audience", value: { users: [U2] }, effective: { users: [U2] } },
  // Doesn't decode: the code reads it as off.
  { ...base, name: "sleep_safe_vehicles", label: "Sleep-safe vehicles", group: "Vehicles", description: "Parks subscriptions.", affects: "vehicles", shape: "vehicle_set", value: { all: "yes" }, effective: {}, malformed: true, updated_by: "psql" },
  { ...base, name: "wake_safety", label: "Wake safety (battery drain experiment)", group: "Vehicles", description: "Experiment switches.", affects: "vehicles", shape: "wake_safety", value: { hold_max: "3h" }, effective: { capture_off: {}, rest_quiet: {}, hold_asleep: {}, hold_check_every: "5m0s", hold_max: "2h0m0s" }, warnings: ["hold_max: must be between 5m0s and 2h0m0s"] },
  { ...base, name: "inactive_account_purge", label: "Inactive account purge", group: "Accounts", description: "Deletes accounts.", risk: "high", shape: "inactive_purge", value: { dry_run: true, all: true }, effective: { dry_run: true, all: true } },
];

type Put = { name: string; body: { value: unknown; if_updated_at: string; confirm?: string } };

async function open(page: Page, opts: { conflict?: boolean } = {}) {
  const puts: Put[] = [];
  const items = ITEMS() as Record<string, unknown>[];
  await stubApi(page);
  await stubAdminUsers(page, USERS);
  await page.route("**/api/admin/audit**", (r) => r.fulfill({ json: { items: [], next_before: null } }));
  await page.route("**/api/admin/config", (r) => r.fulfill({ json: { items, refresh_seconds: 10 } }));
  await page.route("**/api/admin/config/flags/*", (r) => {
    const name = new URL(r.request().url()).pathname.split("/").pop()!;
    const body = r.request().postDataJSON();
    puts.push({ name, body });
    const it = items.find((x) => x.name === name)!;
    if (name === "wake_safety" && (body.value as { hold_max?: string }).hold_max === "3h") {
      return r.fulfill({ status: 400, json: { error: "invalid value: hold_max: must be between 5m0s and 2h0m0s" } });
    }
    if (opts.conflict) {
      const current = { ...it, value: {}, effective: {}, updated_at: "2026-12-01T11:00:00.654321Z" };
      return r.fulfill({ status: 409, json: { error: "someone changed this setting after you loaded it; review the current value", current } });
    }
    Object.assign(it, { value: body.value, effective: body.value, warnings: undefined, malformed: false, updated_at: "2026-12-01T12:00:00.000001Z" });
    return r.fulfill({ json: { saved: true, item: it } });
  });
  await page.goto("/admin/config");
  await expect(page.locator("[data-setting]").first()).toBeVisible();
  return puts;
}
const row = (page: Page, name: string) => page.locator(`[data-setting=${name}]`);

test("lists every setting with its state as the code reads it", async ({ page }) => {
  await open(page);
  await expect(page.getByRole("link", { name: "All settings" })).toHaveAttribute("aria-current", "page");
  // A stray key doesn't make an on-for-everyone flag look off: the state is from `effective`, with a warning.
  await expect(row(page, "rivian_receipts").locator("[data-setting-state]")).toHaveText("Everyone");
  await expect(row(page, "rivian_receipts").locator("[data-setting-warning]")).toContainText('unknown field "note"');
  await expect(row(page, "dcfc_auto_network").locator("[data-setting-state]")).toHaveText("1 user");
  // An unreadable value reads as off, as the code reads it.
  await expect(row(page, "sleep_safe_vehicles").locator("[data-setting-state]")).toHaveText("Off (unreadable value)");
  await expect(row(page, "sleep_safe_vehicles").locator("[data-setting-malformed]")).toBeVisible();
  await expect(row(page, "sleep_safe_vehicles")).toContainText("by psql");
  await expect(row(page, "dcfc_auto_network")).toContainText("by Owner");
  // A listed-only setting shows no state here and links to the page that edits it.
  await expect(row(page, "kill_switch").locator("[data-setting-state]")).toHaveCount(0);
  await expect(row(page, "kill_switch").getByRole("link", { name: "Edited on its own page" })).toHaveAttribute("href", "/admin/config/flags");
  await expect(row(page, "kill_switch").getByRole("button")).toHaveCount(0);
  const res = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa"]).analyze();
  expect(res.violations.map((v) => v.id)).toEqual([]);
});

test("a change is reviewed as before and after, then saved with the version exactly as read", async ({ page }) => {
  const puts = await open(page);
  const r = row(page, "dcfc_auto_network");
  await r.getByRole("button", { name: "Change DC fast charge network detection" }).click();
  // Untouched: nothing to review.
  await expect(r.getByRole("button", { name: "Review change…" })).toBeDisabled();
  await r.getByRole("radio", { name: "Everyone" }).check();
  await r.getByRole("button", { name: "Review change…" }).click();
  const review = r.locator("[data-setting-review]");
  await expect(review.locator("tr[data-changed]")).toHaveText(["On for: 1 userOn for: Everyone"]);
  await r.getByRole("button", { name: "Save change" }).click();
  await expect(r.locator("[data-setting-state]")).toHaveText("Everyone");
  expect(puts).toEqual([{ name: "dcfc_auto_network", body: { value: { all: true }, if_updated_at: V } }]);
});

test("an edit after the review takes the review down", async ({ page }) => {
  await open(page);
  const r = row(page, "dcfc_auto_network");
  await r.getByRole("button", { name: "Change DC fast charge network detection" }).click();
  await r.getByRole("radio", { name: "Everyone" }).check();
  await r.getByRole("button", { name: "Review change…" }).click();
  await expect(r.locator("[data-setting-review]")).toBeVisible();
  await r.getByRole("radio", { name: "Nobody" }).check();
  await expect(r.locator("[data-setting-review]")).toHaveCount(0);
  await expect(r.getByRole("button", { name: "Review change…" })).toBeEnabled();
});

test("a high-risk setting needs its name typed", async ({ page }) => {
  const puts = await open(page);
  const r = row(page, "inactive_account_purge");
  await r.getByRole("button", { name: "Change Inactive account purge" }).click();
  await r.getByRole("checkbox", { name: /Dry run/ }).uncheck();
  await r.getByRole("button", { name: "Review change…" }).click();
  await expect(r.locator("tr[data-changed]")).toHaveText(["Mode: dry runMode: acts"]);
  const save = r.getByRole("button", { name: "Save change" });
  await expect(save).toBeDisabled();
  await r.locator("[data-typed-confirm] input").fill("inactive_account_purge");
  await save.click();
  await expect(r.locator("[data-setting-state]")).toHaveText("On for every eligible account");
  expect(puts).toEqual([{ name: "inactive_account_purge", body: { value: { all: true }, if_updated_at: V, confirm: "inactive_account_purge" } }]);
});

test("an unreadable value can be replaced; vehicle ids are typed one per line", async ({ page }) => {
  const puts = await open(page);
  const r = row(page, "sleep_safe_vehicles");
  await r.getByRole("button", { name: "Change Sleep-safe vehicles" }).click();
  await r.getByRole("textbox", { name: "Vehicles: vehicle ids" }).fill("01-000000002\n01-000000001\n01-000000002");
  await r.getByRole("button", { name: "Review change…" }).click();
  await expect(r.locator("tr[data-changed]")).toHaveText(["Vehicles: No vehiclesVehicles: 2 vehicles"]);
  await r.getByRole("button", { name: "Save change" }).click();
  await expect(r.locator("[data-setting-state]")).toHaveText("2 vehicles");
  expect(puts[0].body.value).toEqual({ vehicles: ["01-000000001", "01-000000002"] });
});

test("a change made meanwhile is refused and shown, never overwritten", async ({ page }) => {
  const puts = await open(page, { conflict: true });
  const r = row(page, "rivian_receipts");
  await r.getByRole("button", { name: "Change Rivian charging receipts" }).click();
  await r.getByRole("radio", { name: "Nobody" }).check();
  await r.getByRole("button", { name: "Review change…" }).click();
  await r.getByRole("button", { name: "Save change" }).click();
  await expect(r.locator("[data-setting-stale]")).toContainText("now reads: Nobody");
  await expect(r.getByRole("button", { name: "Review change…" })).toBeDisabled();
  expect(puts).toHaveLength(1);
  expect(puts[0].body.if_updated_at).toBe(V);
});

test("wake safety shows the clamped hold and the server's refusal of an out-of-range one", async ({ page }) => {
  const puts = await open(page);
  const r = row(page, "wake_safety");
  // Stored as 3h, applied as 2h: the page shows what is applied, and says why.
  await expect(r.locator("[data-setting-state]")).toHaveText("Off");
  await expect(r.locator("[data-setting-warning]")).toContainText("hold_max");
  await r.getByRole("button", { name: /^Change Wake safety/ }).click();
  await expect(r.getByRole("textbox", { name: /Longest hold/ })).toHaveValue("2h0m0s");
  await r.getByRole("checkbox", { name: "Every vehicle" }).nth(2).check();
  await r.getByRole("textbox", { name: /Longest hold/ }).fill("3h");
  await r.getByRole("button", { name: "Review change…" }).click();
  await expect(r.locator("tr[data-changed]")).toHaveText([
    "Hold the subscription while asleep: No vehiclesHold the subscription while asleep: Every vehicle",
    "Longest hold: 2h0m0sLongest hold: 3h",
  ]);
  await r.getByRole("button", { name: "Save change" }).click();
  await expect(r.getByRole("alert")).toContainText("hold_max: must be between");
  await r.getByRole("textbox", { name: /Longest hold/ }).fill("1h");
  await r.getByRole("button", { name: "Review change…" }).click();
  await r.getByRole("button", { name: "Save change" }).click();
  await expect(r.locator("[data-setting-state]")).toHaveText("Hold the subscription while asleep: Every vehicle");
  expect(puts.map((p) => p.body.value)).toEqual([
    { hold_asleep: { all: true }, hold_check_every: "5m0s", hold_max: "3h" },
    { hold_asleep: { all: true }, hold_check_every: "5m0s", hold_max: "1h" },
  ]);
});
