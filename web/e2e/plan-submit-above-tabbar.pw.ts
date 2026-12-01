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
