import fs from "node:fs";
import path from "node:path";
import { expect, test } from "@playwright/test";
import { stubApi } from "./stub";

// #2560: with no truck connected the Plan trip button is the last thing on a form taller than a short phone's screen (393x760 with Safari's bars,
// 320x568). It stays pinned above the tab bar, never behind it.
const j = (b: unknown) => ({ status: 200, contentType: "application/json", body: JSON.stringify(b) });
for (const [w, h] of [[393, 760], [320, 568], [393, 852]]) {
  test(`phone ${w}x${h}: no truck, the Plan trip button is fully above the tab bar`, async ({ page }) => {
    await page.setViewportSize({ width: w, height: h });
    await stubApi(page, { designPreview: ["plan_v2"], rivian: "disconnected", parkedPlace: "unknown" });
    await page.route("**/api/vehicles", (r) => r.fulfill(j([])));
    await page.route("**/api/settings/planner/favorites", (r) => r.fulfill(j([])));
    await page.goto("/trips/plan");
    await expect(page.locator("[data-plan-form]")).toBeVisible();
    const button = page.getByRole("button", { name: "Plan trip" });
    await expect(button).toBeVisible();
    const b = (await button.boundingBox())!;
    const tabs = (await page.locator("nav").last().boundingBox())!;
    expect(b.y).toBeGreaterThanOrEqual(0);
    expect(b.y + b.height, `button ${b.y}-${b.y + b.height} against the tab bar from ${tabs.y}`).toBeLessThanOrEqual(tabs.y);
  });
}

// Tabbing through the form on a short phone: every field that takes focus ends up above the pinned button (not behind it or the tab bar), and the
// button sits on the form's own surface (a mid-scroll still is in the CI artifacts).
test("phone 320x568: tabbing through the form keeps the focused field above the pinned Plan trip button", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 568 });
  await stubApi(page, { designPreview: ["plan_v2"], rivian: "disconnected", parkedPlace: "unknown" });
  await page.route("**/api/vehicles", (r) => r.fulfill(j([])));
  await page.route("**/api/settings/planner/favorites", (r) => r.fulfill(j([])));
  await page.goto("/trips/plan");
  await expect(page.locator("[data-plan-form]")).toBeVisible();
  const row = page.locator("[data-plan-submit]");
  await expect(row).toHaveCSS("position", "sticky");
  await expect(row).not.toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
  await page.evaluate(() => window.scrollTo(0, 70));
  const shots = process.env.PLAN_V2_SHOTS || path.join(process.cwd(), "e2e", "__screenshots__");
  fs.mkdirSync(shots, { recursive: true });
  await page.screenshot({ path: path.join(shots, "plan-submit-mid-scroll-320x568.png") });
  await page.getByRole("button", { name: "Swap From and To" }).focus();
  let seen = 0;
  for (let i = 0; i < 40; i++) {
    await page.keyboard.press("Tab");
    const at = await page.evaluate(() => {
      const el = document.activeElement as HTMLElement | null;
      const form = document.querySelector("[data-plan-form]");
      if (!el || !form?.contains(el) || el.closest("[data-plan-submit]")) return null;
      const r = el.getBoundingClientRect();
      const row = document.querySelector("[data-plan-submit]")!.getBoundingClientRect();
      return { name: el.getAttribute("aria-label") ?? el.id ?? el.tagName, top: r.top, bottom: r.bottom, rowTop: row.top };
    });
    if (!at) { if (seen > 3) break; continue; }
    seen++;
    expect(at.bottom, `${at.name} ends ${at.bottom}, the button row starts ${at.rowTop}`).toBeLessThanOrEqual(at.rowTop + 0.5);
    expect(at.top, at.name).toBeGreaterThanOrEqual(0);
  }
  expect(seen).toBeGreaterThan(3);
});
