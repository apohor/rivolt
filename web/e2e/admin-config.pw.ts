import { expect, test, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { stubApi, stubAdminUsers } from "./stub";
import { e2eNow } from "./clock";

// Admin > All settings (/admin/settings): the registry with each setting's state as the running code
// reads it. An editable setting is changed in an editor, reviewed as before and after, and saved with
// the version that was read; a high-risk one needs its name typed; a change made meanwhile is a 409.
// Times on the page are local: the file pins UTC so a version's clock time reads the same anywhere.
test.use({ timezoneId: "UTC" });

const H = 3_600_000;
const ago = (ms: number) => new Date(e2eNow() - ms).toISOString();
const mk = (id: string, name: string, role = "user") => ({ id, username: `${name.toLowerCase()}@example.com`, email: `${name.toLowerCase()}@example.com`, display_name: name, role, disabled: false, created_at: ago(900 * H), vehicle_count: 1, drive_count: 1, import_count: 0, rivian_connected: true, needs_reauth: false });
const U1 = "11111111-1111-1111-1111-111111111111", U2 = "22222222-2222-2222-2222-222222222222";
const USERS = [mk(U1, "Owner", "admin"), mk(U2, "Ann")];
// A version with microseconds, as Postgres keeps it: a JS Date would drop the last three digits.
const V = "2026-12-01T10:00:00.123456Z";

const base = { affects: "users", risk: "normal", editable: true, updated_by: U1, updated_at: V };
const ITEMS = () => [
  { name: "rivian_upstream_paused", label: "Rivian kill switch", group: "Service", description: "Pauses every call to Rivian.", affects: "everyone", risk: "high", shape: "other", editable: false, edited_at: "/admin/settings/flags", value: { paused: true }, updated_at: V },
  // Stored with a stray key: the code reads it as on for everyone.
  { ...base, name: "rivian_receipts", label: "Rivian charging receipts", group: "Features", description: "Syncs what Rivian billed.", shape: "audience", value: { all: true, note: "x" }, effective: { all: true }, warnings: ['json: unknown field "note"'] },
  { ...base, name: "dcfc_auto_network", label: "DC fast charge network detection", group: "Features", description: "Detects the network.", shape: "audience", value: { users: [U2] }, effective: { users: [U2] } },
  // Doesn't decode: the code reads it as off.
  { ...base, name: "sleep_safe_vehicles", label: "Sleep-safe vehicles", group: "Vehicles", description: "Parks subscriptions.", affects: "vehicles", shape: "vehicle_set", value: { all: "yes" }, effective: {}, malformed: true, updated_by: "psql" },
  { ...base, name: "wake_safety", label: "Wake safety (battery drain experiment)", group: "Vehicles", description: "Experiment switches.", affects: "vehicles", shape: "wake_safety", value: { hold_max: "3h" }, effective: { capture_off: {}, rest_quiet: {}, hold_asleep: {}, hold_check_every: "5m0s", hold_max: "2h0m0s" }, warnings: ["hold_max: must be between 5m0s and 2h0m0s"] },
  { ...base, name: "inactive_account_purge", label: "Inactive account purge", group: "Accounts", description: "Deletes accounts.", risk: "high", shape: "inactive_purge", value: { dry_run: true, all: true }, effective: { dry_run: true, all: true } },
];

type Put = { name: string; body: { value: unknown; if_updated_at: string; confirm?: string; revert_of?: number } };

type Opts = { extra?: Record<string, unknown>[]; conflict?: boolean; purgeOff?: boolean; meanwhile?: boolean; slow?: boolean; wakeCaps?: boolean; to?: string; audit?: unknown[]; history?: Record<string, unknown> };
async function open(page: Page, opts: Opts = {}) {
  const puts: Put[] = [];
  const items = ITEMS() as Record<string, unknown>[];
  // extra: replaces the listed item of the same name, or is added.
  for (const x of opts.extra ?? []) {
    const i = items.findIndex((y) => y.name === x.name);
    if (i >= 0) items[i] = x;
    else items.push(x);
  }
  if (opts.wakeCaps) {
    Object.assign(items.find((x) => x.name === "wake_safety")!, {
      value: { Hold_Max: "1h" },
      effective: { capture_off: {}, rest_quiet: {}, hold_asleep: {}, hold_check_every: "5m0s", hold_max: "1h0m0s" },
      warnings: undefined,
    });
  }
  if (opts.purgeOff) Object.assign(items.find((x) => x.name === "inactive_account_purge")!, { value: {}, effective: {} });
  await stubApi(page);
  await stubAdminUsers(page, USERS);
  await page.route("**/api/admin/audit**", (r) => r.fulfill({ json: { items: opts.audit ?? [], next_before: null } }));
  await page.route("**/api/admin/config/history/*", (r) => {
    const h = opts.history?.[new URL(r.request().url()).pathname.split("/").pop()!];
    return h ? r.fulfill({ json: h }) : r.fulfill({ status: 404, json: { error: "that change can't be reverted here (no stored value)" } });
  });
  await page.route("**/api/admin/config", (r) => r.fulfill({ json: { items, refresh_seconds: 10 } }));
  await page.route("**/api/admin/config/flags/*", async (r) => {
    const name = new URL(r.request().url()).pathname.split("/").pop()!;
    const body = r.request().postDataJSON();
    puts.push({ name, body });
    const it = items.find((x) => x.name === name)!;
    if (opts.slow) await new Promise((res) => setTimeout(res, 600));
    // Like the server: a save with a version that is no longer the row's is refused.
    if (!opts.conflict && body.if_updated_at !== (it.updated_at ?? "")) {
      return r.fulfill({ status: 409, json: { error: "someone changed this setting after you loaded it; review the current value", current: it } });
    }
    if (name === "wake_safety" && (body.value as { hold_max?: string }).hold_max === "3h") {
      return r.fulfill({ status: 400, json: { error: "invalid value: hold_max: must be between 5m0s and 2h0m0s" } });
    }
    if (opts.conflict) {
      const current = { ...it, value: {}, effective: {}, updated_at: "2026-12-01T11:00:00.654321Z" };
      return r.fulfill({ status: 409, json: { error: "someone changed this setting after you loaded it; review the current value", current } });
    }
    Object.assign(it, { value: body.value, effective: body.value, warnings: undefined, malformed: false, updated_at: `2026-12-01T12:00:0${puts.length}.000001Z` });
    if (opts.meanwhile) {
      // Another admin swaps DC fast charge detection from Ann to Owner while this one works.
      Object.assign(items.find((x) => x.name === "dcfc_auto_network")!, { value: { users: [U1] }, effective: { users: [U1] }, updated_at: "2026-12-01T12:30:00.777777Z" });
    }
    return r.fulfill({ json: { saved: true, item: it } });
  });
  await page.goto(opts.to ?? "/admin/settings");
  if (!opts.to) await expect(page.locator("[data-setting]").first()).toBeVisible();
  return puts;
}
const row = (page: Page, name: string) => page.locator(`[data-setting=${name}]`);

test("lists every setting with its state as the code reads it", async ({ page }) => {
  await open(page);
  await expect(page.getByRole("navigation", { name: "Settings tabs" }).getByRole("link", { name: "Runtime" })).toHaveAttribute("aria-current", "page");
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
  await expect(row(page, "rivian_upstream_paused").locator("[data-setting-state]")).toHaveCount(0);
  await expect(row(page, "rivian_upstream_paused").getByRole("link", { name: "Edited on its own page" })).toHaveAttribute("href", "/admin/settings/flags");
  await expect(row(page, "rivian_upstream_paused").getByRole("button")).toHaveCount(0);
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
  await expect(review.locator("tr[data-changed]")).toHaveText(["On for: 1 userOn for: Everyonechanges", "Users removed: Annchanges"]);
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
  await expect(r.locator("tr[data-changed]")).toHaveText(["Mode: dry runMode: actschanges"]);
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
  await expect(r.locator("tr[data-changed]")).toHaveText(["Vehicles: No vehiclesVehicles: 2 vehicleschanges", "Vehicles added: 01-000000001, 01-000000002changes"]);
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
    "Hold the subscription while asleep: No vehiclesHold the subscription while asleep: Every vehiclechanges",
    "Longest hold: 2h0m0sLongest hold: 3hchanges",
  ]);
  await r.getByRole("button", { name: "Save change" }).click();
  await expect(r.getByRole("alert")).toContainText("hold_max: must be between");
  await r.getByRole("textbox", { name: /Longest hold/ }).fill("1h");
  await r.getByRole("button", { name: "Review change…" }).click();
  await r.getByRole("button", { name: "Save change" }).click();
  await expect(r.locator("[data-setting-state]")).toHaveText("Hold the subscription while asleep: Every vehicle");
  // The check interval was never set: it stays the default, not written into the stored value.
  expect(puts.map((p) => p.body.value)).toEqual([
    { hold_asleep: { all: true }, hold_max: "3h" },
    { hold_asleep: { all: true }, hold_max: "1h" },
  ]);
});

test("a save carries the version the editor opened with, even after the list reloads", async ({ page }) => {
  const puts = await open(page, { meanwhile: true });
  const d = row(page, "dcfc_auto_network");
  await d.getByRole("button", { name: "Change DC fast charge network detection" }).click();
  await d.getByRole("radio", { name: "Everyone" }).check();
  // Saving another row reloads the list, which now carries another admin's change to this one.
  const rr = row(page, "rivian_receipts");
  await rr.getByRole("button", { name: "Change Rivian charging receipts" }).click();
  await rr.getByRole("radio", { name: "Nobody" }).check();
  await rr.getByRole("button", { name: "Review change…" }).click();
  await rr.getByRole("button", { name: "Save change" }).click();
  await expect(rr.locator("[data-setting-state]")).toHaveText("Nobody");
  await expect(d.locator("[data-setting-state]")).toHaveText("1 user");
  await expect(d).toContainText("12:30"); // the reloaded row (the file runs in UTC)
  // The open editor still saves with the version it loaded: refused, never a silent overwrite.
  await d.getByRole("button", { name: "Review change…" }).click();
  await d.getByRole("button", { name: "Save change" }).click();
  await expect(d.locator("[data-setting-stale]")).toBeVisible();
  expect(puts[1]).toEqual({ name: "dcfc_auto_network", body: { value: { all: true }, if_updated_at: V } });
});

test("swapping one user for another shows who is removed and who is added", async ({ page }) => {
  const puts = await open(page);
  const r = row(page, "dcfc_auto_network");
  await r.getByRole("button", { name: "Change DC fast charge network detection" }).click();
  await r.getByRole("checkbox", { name: /Ann/ }).uncheck();
  await r.getByRole("searchbox", { name: /Search users/ }).fill("own");
  await r.getByRole("checkbox", { name: /Owner/ }).check();
  await r.getByRole("button", { name: "Review change…" }).click();
  await expect(r.locator("tr[data-changed]")).toHaveText(["Users removed: Annchanges", "Users added: Ownerchanges"]);
  await r.getByRole("button", { name: "Save change" }).click();
  await expect.poll(() => puts.length).toBe(1);
  expect(puts[0].body.value).toEqual({ users: [U1] });
});

test("turning the purge on from off starts as a dry run, and the review names the mode and the accounts", async ({ page }) => {
  const puts = await open(page, { purgeOff: true });
  const r = row(page, "inactive_account_purge");
  await expect(r.locator("[data-setting-state]")).toHaveText("Off");
  await r.getByRole("button", { name: "Change Inactive account purge" }).click();
  await expect(r.getByRole("checkbox", { name: /Dry run/ })).toBeChecked();
  await r.getByRole("radio", { name: "Selected users" }).check();
  await r.getByRole("searchbox", { name: /Search users/ }).fill("ann");
  await r.getByRole("checkbox", { name: /Ann/ }).check();
  await r.getByRole("button", { name: "Review change…" }).click();
  await expect(r.locator("[data-setting-review] tr").filter({ hasText: "Mode:" })).toHaveText("Mode: offMode: dry runchanges");
  await expect(r.locator("[data-setting-review]")).toContainText("Would act on: Ann");
  await r.locator("[data-typed-confirm] input").fill("inactive_account_purge");
  await r.getByRole("button", { name: "Save change" }).click();
  await expect(r.locator("[data-setting-state]")).toHaveText("Dry run (counts only)");
  expect(puts[0].body.value).toEqual({ dry_run: true, users: [U2] });
});

test("focus moves into the editor and onto the review; changed rows say so in text", async ({ page }) => {
  await open(page);
  const r = row(page, "dcfc_auto_network");
  await r.getByRole("button", { name: "Change DC fast charge network detection" }).click();
  await expect(r.locator("[data-setting-editor]")).toBeFocused();
  await r.getByRole("radio", { name: "Everyone" }).check();
  await r.getByRole("button", { name: "Review change…" }).click();
  await expect(r.locator("[data-setting-review-step]")).toBeFocused();
  await expect(r.locator("tr[data-changed]").first()).toContainText("changes");
  await expect(r.locator("tr:not([data-changed])").filter({ hasText: "changes" })).toHaveCount(0);
});

test("the high-risk save can't be sent twice while one is in flight", async ({ page }) => {
  const puts = await open(page, { slow: true });
  const r = row(page, "inactive_account_purge");
  await r.getByRole("button", { name: "Change Inactive account purge" }).click();
  await r.getByRole("checkbox", { name: /Dry run/ }).uncheck();
  await r.getByRole("button", { name: "Review change…" }).click();
  await r.locator("[data-typed-confirm] input").fill("inactive_account_purge");
  await r.getByRole("button", { name: "Save change" }).click();
  await expect(r.getByRole("button", { name: "Saving…" })).toBeDisabled();
  await expect(r.locator("[data-setting-state]")).toHaveText("On for every eligible account");
  expect(puts).toHaveLength(1);
});

test("focus returns to Review change… after Back or Cancel, and to Change… after Close", async ({ page }) => {
  await open(page);
  const r = row(page, "dcfc_auto_network");
  await r.getByRole("button", { name: "Change DC fast charge network detection" }).click();
  await r.getByRole("radio", { name: "Everyone" }).check();
  await r.getByRole("button", { name: "Review change…" }).click();
  await r.getByRole("button", { name: "Back" }).click();
  await expect(r.getByRole("button", { name: "Review change…" })).toBeFocused();
  await r.getByRole("button", { name: "Close" }).click();
  await expect(r.getByRole("button", { name: "Change DC fast charge network detection" })).toBeFocused();
  // The typed confirm's Cancel does the same.
  const p = row(page, "inactive_account_purge");
  await p.getByRole("button", { name: "Change Inactive account purge" }).click();
  await p.getByRole("checkbox", { name: /Dry run/ }).uncheck();
  await p.getByRole("button", { name: "Review change…" }).click();
  await p.locator("[data-typed-confirm]").getByRole("button", { name: "Cancel" }).click();
  await expect(p.getByRole("button", { name: "Review change…" })).toBeFocused();
});

test("a wake duration stored with other capitals is kept, not dropped", async ({ page }) => {
  const puts = await open(page, { wakeCaps: true });
  const r = row(page, "wake_safety");
  await r.getByRole("button", { name: /^Change Wake safety/ }).click();
  await expect(r.getByRole("textbox", { name: /Longest hold/ })).toHaveValue("1h0m0s");
  await r.getByRole("checkbox", { name: "Every vehicle" }).nth(2).check();
  await r.getByRole("button", { name: "Review change…" }).click();
  await r.getByRole("button", { name: "Save change" }).click();
  await expect.poll(() => puts.length).toBe(1);
  expect(puts[0].body.value).toEqual({ hold_asleep: { all: true }, hold_max: "1h0m0s" });
});

// Revert from the audit log: a settings change whose value before is kept shows Revert…, which opens that
// setting's editor at the value before; the review compares it with what is stored now, and the save goes
// through the same versioned route, marked as a revert.
const auditRow = (id: number, name: string, revertible: boolean) => ({
  id, at: ago(2 * H), actor_user_id: U1, action: `flag.${name}`, target_type: "flag", target_id: name, details: {}, ip: "10.0.0.1", outcome: "ok", status: 200, revertible,
});
const HIST = (before: unknown, changedSince = false) => ({
  audit_id: 41, name: "dcfc_auto_network", at: "2026-12-01T09:00:00Z", before, before_missing: before === null, before_effective: before ?? {},
  after: { users: [U2] }, changed_since: changedSince, item: ITEMS()[2],
});

test("Revert… on an audit row opens the editor at the value before, and saves it as a revert", async ({ page }) => {
  const puts = await open(page, { to: "/admin/audit", audit: [auditRow(41, "dcfc_auto_network", true), auditRow(40, "rivian_receipts", false)], history: { "41": HIST({ users: [U1] }) } });
  await expect(page.locator('[data-audit-row="40"]').getByRole("link", { name: /Revert/ })).toHaveCount(0);
  await page.locator('[data-audit-row="41"]').getByRole("link", { name: "Revert this change to dcfc_auto_network" }).click();
  await expect(page).toHaveURL(/\/admin\/settings\?revert=41$/);
  const r = row(page, "dcfc_auto_network");
  await expect(r.locator("[data-setting-revert]")).toContainText("Reverting the change of");
  await expect(r.locator("[data-setting-revert]")).toContainText("Review it against the value stored now.");
  await expect(r.getByRole("checkbox", { name: /Owner/ })).toBeChecked();
  await r.getByRole("button", { name: "Review change…" }).click();
  await expect(r.locator("tr[data-changed]")).toHaveText(["Users removed: Annchanges", "Users added: Ownerchanges"]);
  const res = await new AxeBuilder({ page }).include("[data-setting=dcfc_auto_network]").withTags(["wcag2a", "wcag2aa"]).analyze();
  expect(res.violations.map((v) => v.id)).toEqual([]);
  await r.getByRole("button", { name: "Save change" }).click();
  await expect.poll(() => puts.length).toBe(1);
  expect(puts[0]).toEqual({ name: "dcfc_auto_network", body: { value: { users: [U1] }, if_updated_at: V, revert_of: 41 } });
  // Done: the editor closes and the URL drops the revert, so a reload doesn't reopen it.
  await expect(r.locator("[data-setting-editor]")).toHaveCount(0);
  await expect(page).toHaveURL(/\/admin\/settings$/);
});

test("a revert to the value already stored has nothing to save", async ({ page }) => {
  await open(page, { to: "/admin/settings?revert=41", history: { "41": HIST({ users: [U2] }) } });
  const r = row(page, "dcfc_auto_network");
  await expect(r.locator("[data-setting-revert]")).toContainText("The setting already has that value.");
  await expect(r.locator("[data-setting-revert]")).not.toContainText("changed again");
  await expect(r.getByRole("button", { name: "Review change…" })).toBeDisabled();
  await r.getByRole("button", { name: "Close" }).click();
  await expect(page).toHaveURL(/\/admin\/settings$/);
  await expect(r.getByRole("button", { name: "Change DC fast charge network detection" })).toBeFocused();
});

test("reverting the change that first set a setting goes back to the default", async ({ page }) => {
  const puts = await open(page, { to: "/admin/settings?revert=41", history: { "41": HIST(null) } });
  const r = row(page, "dcfc_auto_network");
  await expect(r.locator("[data-setting-revert]")).toContainText("(never set, the default)");
  await expect(r.getByRole("radio", { name: "Nobody" })).toBeChecked();
  await r.getByRole("button", { name: "Review change…" }).click();
  await r.getByRole("button", { name: "Save change" }).click();
  await expect.poll(() => puts.length).toBe(1);
  expect(puts[0].body).toEqual({ value: {}, if_updated_at: V, revert_of: 41 });
});

test("a change that can't be reverted says so and opens no editor", async ({ page }) => {
  await open(page, { to: "/admin/settings?revert=99" });
  await expect(page.getByText("Can't revert that change")).toBeVisible();
  await expect(page.locator("[data-setting-editor]")).toHaveCount(0);
});

test("reverting a change that was changed again says so, and editing back to the stored value can't be saved", async ({ page }) => {
  await open(page, { to: "/admin/settings?revert=41", history: { "41": HIST({ users: [U1] }, true) } });
  const r = row(page, "dcfc_auto_network");
  await expect(r.locator("[data-setting-revert]")).toContainText("reverting it also undoes those later changes");
  await expect(r.getByRole("button", { name: "Review change…" })).toBeEnabled();
  // Edited back to what is stored now (Ann only): nothing would change.
  await r.getByRole("checkbox", { name: /Owner/ }).uncheck();
  await r.getByRole("searchbox", { name: /Search users/ }).fill("ann");
  await r.getByRole("checkbox", { name: /Ann/ }).check();
  await expect(r.getByRole("button", { name: "Review change…" })).toBeDisabled();
});

// The kill switch, trip planner and the two caps moved into the registry (they had their own routes): each is edited
// here, reviewed as before and after, and saved through the registry route; the kill switch is high risk.
const MOVED = () => [
  { ...base, name: "rivian_upstream_paused", label: "Rivian kill switch", group: "Service", affects: "everyone", risk: "high", shape: "kill_switch", value: { paused: false }, effective: { paused: false } },
  { ...base, name: "signup_cap", label: "Signup cap", group: "Accounts", affects: "everyone", shape: "limit", limit_field: "limit", limit_min: 0, value: { limit: 100, actor: "admin" }, effective: { limit: 100 } },
  { ...base, name: "ai_call_cap", label: "AI daily call cap", group: "Cost", shape: "limit", limit_field: "daily_limit", limit_min: 0, value: {}, effective: { daily_limit: 0 } },
  { ...base, name: "trip_planner_enabled", label: "Trip planner", group: "Features", affects: "everyone", shape: "switch", value: { enabled: true }, effective: { enabled: true } },
];

test("the kill switch, planner and caps are edited here, through the registry", async ({ page }) => {
  const items = MOVED();
  const puts = await open(page, { extra: items });
  const ks = row(page, "rivian_upstream_paused");
  await expect(ks.locator("[data-setting-state]")).toHaveText("Calls flowing");
  await expect(row(page, "ai_call_cap").locator("[data-setting-state]")).toHaveText("No cap");
  await expect(row(page, "trip_planner_enabled").locator("[data-setting-state]")).toHaveText("On");

  const cap = row(page, "signup_cap");
  await expect(cap.locator("[data-setting-state]")).toHaveText("100");
  await cap.getByRole("button", { name: "Change Signup cap" }).click();
  const box = cap.getByRole("textbox", { name: /Accounts allowed/ });
  await box.fill("12.5");
  await expect(cap.getByRole("alert")).toContainText("A whole number");
  await expect(cap.getByRole("button", { name: "Review change…" })).toBeDisabled();
  await box.fill("150");
  await cap.getByRole("button", { name: "Review change…" }).click();
  await expect(cap.locator("tr[data-changed]")).toHaveText(["Limit: 100Limit: 150changes"]);
  await cap.getByRole("button", { name: "Save change" }).click();
  await expect(cap.locator("[data-setting-state]")).toHaveText("150");

  await ks.getByRole("button", { name: "Change Rivian kill switch" }).click();
  await ks.getByRole("checkbox", { name: /Pause every Rivian call/ }).check();
  await ks.getByRole("textbox", { name: /Reason/ }).fill("Rivian is blocking us");
  await ks.getByRole("button", { name: "Review change…" }).click();
  await expect(ks.locator("tr[data-changed]")).toHaveText(["Rivian calls: flowingRivian calls: pausedchanges", "Reason: noneReason: Rivian is blocking uschanges"]);
  // Typed exactly, so a phone keyboard must not capitalize or correct it (iOS capitalizes the first letter by default).
  const typed = ks.locator("[data-typed-confirm] input");
  await expect(typed).toHaveAttribute("autocapitalize", "none");
  await expect(typed).toHaveAttribute("autocorrect", "off");
  await expect(typed).toHaveAttribute("spellcheck", "false");
  await typed.fill("rivian_upstream_paused");
  await ks.getByRole("button", { name: "Save change" }).click();
  await expect(ks.locator("[data-setting-state]")).toHaveText("Paused: Rivian is blocking us");
  expect(puts).toEqual([
    { name: "signup_cap", body: { value: { limit: 150 }, if_updated_at: V } },
    { name: "rivian_upstream_paused", body: { value: { paused: true, reason: "Rivian is blocking us" }, if_updated_at: V, confirm: "rivian_upstream_paused" } },
  ]);
  const res = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa"]).analyze();
  expect(res.violations.map((v) => v.id)).toEqual([]);
});

test("the status line names an unreadable setting first and its button opens that editor", async ({ page }) => {
  await open(page);
  const line = page.locator("[data-admin-settings] [data-status-line]");
  await expect(line).toHaveAttribute("data-status-line", "unknown");
  await expect(line.getByRole("heading")).toHaveText("1 setting's stored value can't be read");
  await expect(line).toContainText("Sleep-safe vehicles: the running code doesn't use it.");
  await line.getByRole("button", { name: "Fix Sleep-safe vehicles" }).click();
  await expect(page).toHaveURL(/\?edit=sleep_safe_vehicles$/);
  await expect(row(page, "sleep_safe_vehicles").getByRole("button", { name: "Close" })).toBeVisible();
  await expect(line.getByRole("button", { name: "Fix Sleep-safe vehicles" })).toHaveCount(0);
  await row(page, "sleep_safe_vehicles").getByRole("button", { name: "Close" }).click();
  await expect(page).toHaveURL(/\/admin\/settings$/); // closing takes ?edit off
});

test("a paused kill switch is the line, with Resume; ?edit= opens a setting's editor from a link", async ({ page }) => {
  const clean = ITEMS().filter((x) => !x.malformed && x.name !== "rivian_upstream_paused");
  const items = MOVED().map((x) => (x.name === "rivian_upstream_paused" ? { ...x, value: { paused: true, reason: "Rivian is blocking us" }, effective: { paused: true, reason: "Rivian is blocking us" } } : x));
  await open(page, { extra: [...items, ...clean], to: "/admin/settings?edit=signup_cap" });
  await page.route("**/api/admin/config", (r) => r.fulfill({ json: { items: [...items, ...clean], refresh_seconds: 10 } }));
  await page.reload();
  const line = page.locator("[data-admin-settings] [data-status-line]");
  await expect(row(page, "signup_cap").getByRole("textbox", { name: /Accounts allowed/ })).toBeVisible();
  await expect(line).toHaveAttribute("data-status-line", "bad");
  await expect(line.getByRole("heading")).toHaveText("Rivian calls are paused for every user");
  await line.getByRole("button", { name: "Resume Rivian calls…" }).click();
  await expect(page).toHaveURL(/\?edit=rivian_upstream_paused$/);
  await expect(row(page, "rivian_upstream_paused").getByRole("checkbox", { name: /Pause every Rivian call/ })).toBeChecked();
  const res = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa"]).analyze();
  expect(res.violations.map((v) => v.id)).toEqual([]);
});

test("with every setting readable and calls flowing, the line is OK", async ({ page }) => {
  const items = [...MOVED(), ...ITEMS().filter((x) => !x.malformed && x.name !== "rivian_upstream_paused")];
  await open(page);
  await page.route("**/api/admin/config", (r) => r.fulfill({ json: { items, refresh_seconds: 10 } }));
  await page.reload();
  const line = page.locator("[data-admin-settings] [data-status-line]");
  await expect(line).toHaveAttribute("data-status-line", "ok");
  await expect(line.getByRole("heading")).toHaveText(`All ${items.length} settings read cleanly`);
});
