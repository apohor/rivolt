import fs from "node:fs";
import path from "node:path";
import { expect, test, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { stubApi } from "./stub";

// Now: Rivian refuses the account this truck (/now says access: "refused"). A calm banner with a button to Settings; nothing otherwise.
const SHOTS = path.join(process.cwd(), "e2e", "__screenshots__");
test.beforeAll(() => fs.mkdirSync(SHOTS, { recursive: true }));

async function open(page: Page, refused: boolean) {
  await stubApi(page, { scenario: "parked", nowEndpoint: true, accessRefused: refused });
  await page.goto("/");
  await expect(page.getByTestId("now-live-link")).toBeVisible();
}

for (const theme of ["dark", "light"] as const) {
  for (const [label, w, h] of [["phone", 393, 852], ["desktop", 1440, 900]] as const) {
    test(`refused banner · ${label} ${w}px · ${theme}`, async ({ browser }) => {
      const ctx = await browser.newContext({ viewport: { width: w, height: h }, colorScheme: theme, locale: "en-US" });
      const page = await ctx.newPage();
      await page.addInitScript(([t]) => localStorage.setItem("rivolt.theme", t), [theme]);
      await open(page, true);
      const note = page.getByTestId("access-refused");
      await expect(note).toBeVisible();
      await expect(note).toContainText("Rivian isn't giving Rivolt access to this truck right now");
      await expect(note).toContainText("sign out of Rivian in Rivolt Settings and sign back in");
      await expect(page.getByTestId("access-refused").getByRole("link", { name: "Open Settings" })).toHaveAttribute("href", "/settings?tab=account");
      expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1)).toBe(false);
      await page.waitForTimeout(500);
      await page.screenshot({ path: path.join(SHOTS, `access-refused-${label}-${theme}.png`) });
      const ax = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).exclude(".maplibregl-map").analyze();
      const summary = ax.violations.map((x) => `${x.id}: ${x.nodes.slice(0, 3).map((n) => n.target.join(" ")).join(" | ")}`);
      expect(summary, summary.join("\n")).toEqual([]);
      await ctx.close();
    });
  }
}

test("phone: the button opens Settings", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 393, height: 852 } });
  const page = await ctx.newPage();
  await open(page, true);
  await page.getByTestId("access-refused").getByRole("link", { name: "Open Settings" }).click();
  await expect(page).toHaveURL(/\/settings\?tab=account/);
  await ctx.close();
});

test("phone: no banner when access is not refused", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 393, height: 852 } });
  const page = await ctx.newPage();
  await open(page, false);
  await expect(page.getByTestId("access-refused")).toHaveCount(0);
  await ctx.close();
});
