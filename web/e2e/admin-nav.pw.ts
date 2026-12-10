import { expect, test } from "@playwright/test";
import { stubApi, stubAdminUsers } from "./stub";

// The six pages: every URL from before them lands on its new place (bookmarks, links in alerts), keeping its query;
// on a phone the sidebar is a bottom bar of four pages and More.
const MOVED: [string, string][] = [
  ["/admin/vehicles?f=quiet", "/admin/fleet/vehicles?f=quiet"],
  ["/admin/activity", "/admin/fleet/activity"],
  ["/admin/errors", "/admin/problems"],
  ["/admin/config?revert=41", "/admin/settings?revert=41"],
  ["/admin/config/flags", "/admin/settings"],
  ["/admin/settings/flags", "/admin/settings"],
  ["/admin/config/ai", "/admin/settings/ai"],
  ["/admin/config/tuning", "/admin/settings/tuning"],
  ["/admin/config/deploy", "/admin/settings/deploy"],
  ["/admin#operations", "/admin/settings"],
];

test("old admin URLs open the same view at its new place", async ({ page }) => {
  await stubApi(page);
  await stubAdminUsers(page, []);
  for (const [from, to] of MOVED) {
    await page.goto(from);
    await expect(page, from).toHaveURL(new RegExp(`${to.replace(/[?/]/g, "\\$&")}$`));
    await expect(page.getByText("There is no admin page here")).toHaveCount(0);
  }
  await page.goto("/admin/nope");
  await expect(page.getByText("There is no admin page here")).toBeVisible();
});

test("phone: with More focused, a mouse click on a menu link still goes there", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 393, height: 800 } });
  const page = await ctx.newPage();
  await stubApi(page);
  await stubAdminUsers(page, []);
  await page.goto("/admin/users");
  const bar = page.getByRole("navigation", { name: "Admin pages" });
  const more = bar.getByRole("button", { name: "More" });
  await more.focus();
  await page.keyboard.press("Enter"); // opened from the keyboard: More keeps focus
  await expect(more).toHaveAttribute("aria-expanded", "true");
  await bar.getByRole("link", { name: "Audit" }).click(); // WebKit gives the blur no relatedTarget here
  await expect(page).toHaveURL(/\/admin\/audit$/);
  // And after Escape put focus back on More.
  await more.click();
  await page.keyboard.press("Escape");
  await expect(more).toBeFocused();
  await more.click();
  await bar.getByRole("link", { name: "Settings" }).click();
  await expect(page).toHaveURL(/\/admin\/settings$/);
  await ctx.close();
});

test("phone: four pages and More in a bottom bar; More opens the rest and closes on Escape", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 800 } });
  const page = await ctx.newPage();
  await stubApi(page);
  await stubAdminUsers(page, []);
  await page.goto("/admin/users");
  const bar = page.getByRole("navigation", { name: "Admin pages" });
  await expect(bar).toHaveCount(1); // the sidebar is not there
  await expect(bar.getByRole("link")).toHaveText(["Status", "Problems", "People", "Fleet"]);
  await expect(bar.getByRole("link", { name: "People" })).toHaveAttribute("aria-current", "page");
  const more = bar.getByRole("button", { name: "More" });
  await more.click();
  await expect(more).toHaveAttribute("aria-expanded", "true");
  await page.keyboard.press("Escape");
  await expect(more).toHaveAttribute("aria-expanded", "false");
  await expect(more).toBeFocused(); // focus goes back to More, not to the page
  // Tabbing out of the bar closes it too.
  await more.click();
  await bar.getByRole("link", { name: "Audit" }).focus();
  await page.keyboard.press("Tab");
  await expect(more).toHaveAttribute("aria-expanded", "false");
  await more.click();
  await bar.getByRole("link", { name: "Audit" }).click();
  await expect(page).toHaveURL(/\/admin\/audit$/);
  await expect(more).toHaveAttribute("aria-expanded", "false"); // closes on the way
  expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1)).toBe(false);
  await ctx.close();
});
