import { expect, test, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { stubApi, stubAdminUsers } from "./stub";
import { e2eNow } from "./clock";

// Problems (/admin/problems): everything open in one list, each row with its own action. Firing alerts, failed
// sign-in removals (Retry, unless the person has an account again) and settings whose stored value doesn't decode
// sit next to the fleet's failing kinds (those are covered in admin-fleet.pw.ts).
const ok = { status: "ok" };
const iso = (ms: number) => new Date(e2eNow() - ms).toISOString();
const HEALTH = {
  generated_at: iso(5_000), version: "0.36.20", kill_switch: { ...ok, paused: false },
  alerts: { ...ok, items: [{ name: "RivoltBackupLate", severity: "warning", since: iso(40 * 60_000) }, { name: "RivoltDBDown", severity: "critical", since: iso(5 * 60_000) }] },
  rivian: { ...ok, window: "24h", results: { success: 10 }, error_rate: 0, breaker_state: 0, breaker_trips: {}, rate_limited: {} },
  vehicles: { ...ok, leased: 1, streaming: 1 }, disk: { ...ok, used_pct: 30 }, backup: { ...ok, age_seconds: 3600 },
};
const ITEM = { group: "Features", description: "", affects: "users", risk: "normal", shape: "audience", editable: true, updated_at: iso(3_600_000) };

async function open(page: Page, o: { idpRetry?: number; health?: unknown } = {}) {
  const retried: string[] = [];
  await stubApi(page); // its sign-in removal failures: f1 (retry) and f2 (account exists again)
  await stubAdminUsers(page, []);
  await page.route("**/api/admin/health-summary", (r) => r.fulfill({ json: o.health ?? HEALTH }));
  await page.route("**/api/admin/fleet/errors", (r) => r.fulfill({ json: { sample: 20, import_window_hours: 168, no_data_after_hours: 2, kinds: [{ kind: "reauth_needed", count: 0, user_ids: [] }] } }));
  await page.route("**/api/admin/config", (r) => r.fulfill({ json: { refresh_seconds: 10, items: [
    { ...ITEM, name: "rivian_receipts", label: "Rivian receipts", value: { all: "yes" }, malformed: true },
    { ...ITEM, name: "dcfc_auto_network", label: "DCFC auto network", value: { all: true }, effective: { all: true } },
  ] } }));
  await page.route("**/api/admin/idp-delete-failures/*/retry", (r) => {
    retried.push(r.request().url().split("/").at(-2)!);
    return r.fulfill(o.idpRetry ? { status: o.idpRetry, json: { error: "identity provider returned 503" } } : { status: 204 });
  });
  await page.goto("/admin/problems");
  await expect(page.locator("[data-admin-problems]")).toBeVisible();
  return retried;
}
const row = (page: Page, id: string) => page.locator(`[data-row="${id}"]`);

test("one list: alerts, failed sign-in removals and an unreadable setting, each with its action", async ({ page }) => {
  await open(page);
  const line = page.locator("[data-status-line]");
  await expect(line).toHaveAttribute("data-status-line", "bad"); // a critical alert
  await expect(line.getByRole("heading")).toHaveText("5 open problems");
  await expect(page.locator("[data-row^=alert-]")).toHaveCount(2);
  await expect(page.locator("[data-row^=alert-RivoltDBDown]")).toHaveAttribute("data-tone", "bad");
  await expect(page.locator("[data-row^=alert-RivoltBackupLate]")).toContainText("RivoltBackupLate · warning · firing since 40m ago");
  await expect(row(page, "idp-f1").getByRole("button", { name: "Retry" })).toBeVisible();
  await expect(row(page, "idp-f2")).toContainText("Delete that account instead of retrying");
  await expect(row(page, "idp-f2").getByRole("button")).toHaveCount(0);
  // That account by id: a search by name could match more than one.
  await expect(row(page, "idp-f2").getByRole("link", { name: "open returned-user@example.com" })).toHaveAttribute("href", "/admin/users/33333333-3333-3333-3333-333333333333");
  await expect(row(page, "setting-rivian_receipts")).toHaveAttribute("data-tone", "unknown");
  await expect(row(page, "setting-rivian_receipts")).toContainText("Rivian receipts: the stored value doesn't decode");
  await expect(row(page, "setting-rivian_receipts").getByRole("link", { name: "Fix" })).toHaveAttribute("href", "/admin/settings");
  await expect(row(page, "setting-dcfc_auto_network")).toHaveCount(0);
  await expect(page.locator("[data-error-kind=reauth_needed]")).toContainText("None."); // under Clear
  const ax = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).analyze();
  expect(ax.violations.map((v) => v.id)).toEqual([]);
});

test("Retry posts for that failure, and a failed retry says so on its row", async ({ page }) => {
  const retried = await open(page, { idpRetry: 502 });
  await row(page, "idp-f1").getByRole("button", { name: "Retry" }).click();
  await expect(row(page, "idp-f1").getByRole("status")).toContainText("Still failing");
  expect(retried).toEqual(["f1"]);
});

test("nothing open reads No open problems", async ({ page }) => {
  await stubApi(page);
  await page.route("**/api/admin/health-summary", (r) => r.fulfill({ json: { ...HEALTH, alerts: { ...ok, items: [] } } }));
  await page.route("**/api/admin/fleet/errors", (r) => r.fulfill({ json: { sample: 20, import_window_hours: 168, no_data_after_hours: 2, kinds: [] } }));
  await page.route("**/api/admin/idp-delete-failures", (r) => r.fulfill({ json: [] }));
  await page.route("**/api/admin/config", (r) => r.fulfill({ json: { refresh_seconds: 10, items: [] } }));
  await page.goto("/admin/problems");
  await expect(page.locator("[data-status-line]")).toHaveAttribute("data-status-line", "ok");
  await expect(page.locator("[data-status-line]").getByRole("heading")).toHaveText("No open problems");
  await expect(page.locator("[data-row]")).toHaveCount(0);
});

test("a failed refetch drops the cached sign-in removal and settings rows instead of showing them as open", async ({ page }) => {
  await page.clock.install();
  await open(page);
  await expect(row(page, "idp-f1")).toBeVisible();
  await expect(row(page, "setting-rivian_receipts")).toBeVisible();
  await page.route("**/api/admin/idp-delete-failures", (r) => r.fulfill({ status: 500, json: { error: "boom" } }));
  await page.route("**/api/admin/config", (r) => r.fulfill({ status: 500, json: { error: "boom" } }));
  await page.clock.runFor(31_000); // the next 30 s read
  await expect(row(page, "idp-f1")).toHaveCount(0);
  await expect(row(page, "setting-rivian_receipts")).toHaveCount(0);
  await expect(page.locator("[data-status-line]")).toContainText("sign-in removal failures");
  await expect(page.locator("[data-status-line]")).toContainText("settings");
});
