import { expect, test } from "@playwright/test";
import { stubApi } from "./stub";

// The demo marks Pro features with a small "Pro" tag and a "Part of Pro" line; nothing sells anything there; the signed-in app is unchanged.
test("demo: Pro tags on the Truck cards, Activity, Money and the planner; no price or buy control", async ({ page }) => {
  await stubApi(page, { demo: true, signedIn: false });
  await page.goto("/demo/truck");
  await expect(page.getByRole("heading", { name: /Battery capacity/ })).toBeVisible();
  for (const name of [/Battery capacity/, /Trends for your truck/, /Range at different temperatures/]) {
    await expect(page.getByRole("heading", { name }).locator("[data-pro-tag]")).toHaveCount(1);
  }
  await page.goto("/demo/activity");
  await expect(page.locator("[data-pro-note]")).toContainText("Full history is part of Pro");
  await page.goto("/demo/money");
  await expect(page.locator("[data-pro-note]")).toContainText("Full history is part of Pro");
  await page.goto("/demo/trips/plan");
  await expect(page.locator("[data-pro-note]").first()).toContainText("Trip planning is part of Pro");
  await expect(page.getByRole("tab", { name: /Plan vs actual/ }).locator("[data-pro-tag]")).toHaveCount(1);
  await expect(page.getByText(/Pro tier|Subscribe|Upgrade|\$3\.99/i)).toHaveCount(0);
  await expect(page.locator("[data-pro-note] a, [data-pro-note] button, [data-pro-tag] a, [data-pro-tag] button")).toHaveCount(0);
});

test("signed-in app: no Pro tag or note on the same pages", async ({ page }) => {
  await stubApi(page, { signedIn: true });
  for (const url of ["/truck", "/activity", "/money", "/trips/plan"]) {
    await page.goto(url);
    await expect(page.locator("[data-app-main]")).toBeVisible();
    await page.waitForTimeout(800);
    await expect(page.locator("[data-pro-tag], [data-pro-note]")).toHaveCount(0);
  }
});
