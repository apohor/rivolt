import { expect, test } from "@playwright/test";
import { stubApi } from "./stub";

// WCAG 1.4.10 reflow on Settings: at 320 px wide with text at 200% (a 400% zoom of a 1280 px window) nothing runs off the side. Every
// Settings section is opened through its own tab, and every element wider than the window is named when one is.
test("Settings at 320 px and 200% text: no section runs off the side", async ({ browser }) => {
  test.setTimeout(120_000);
  const ctx = await browser.newContext({ viewport: { width: 320, height: 640 }, colorScheme: "dark" });
  const page = await ctx.newPage();
  await stubApi(page);
  await page.goto("/settings");
  await page.addStyleTag({ content: "html { font-size: 200% !important; }" });
  const nav = page.getByRole("navigation", { name: /sections/i });
  await expect(nav).toBeVisible();
  // /admin is not a Settings section: it opens in the admin frame, outside this layout (its own specs check its widths).
  const hrefs = (await nav.getByRole("link").evaluateAll((els) => els.map((e) => (e as HTMLAnchorElement).getAttribute("href") || ""))).filter((h) => !h.startsWith("/admin"));
  expect(hrefs.length).toBeGreaterThan(1);
  for (const href of hrefs) {
    await page.goto(href);
    await page.addStyleTag({ content: "html { font-size: 200% !important; }" });
    await expect(nav).toBeVisible();
    // Cards that fill in after their data arrives (the Trends range control on /truck) must be on the page when it is measured.
    await page.waitForLoadState("networkidle");
    const wide = await page.evaluate(() =>
      [...document.querySelectorAll<HTMLElement>("body *")]
        .filter((el) => el.getBoundingClientRect().right > window.innerWidth + 1 && getComputedStyle(el).position !== "fixed" && !el.closest("[data-scroll-x]"))
        .slice(0, 8)
        .map((el) => `${el.tagName.toLowerCase()}${el.id ? "#" + el.id : ""}.${String(el.className).split(" ").slice(0, 3).join(".")} right=${Math.round(el.getBoundingClientRect().right)} "${(el.textContent || "").trim().slice(0, 30)}"`),
    );
    expect(wide, `${href}: elements wider than the window`).toEqual([]);
  }
  await ctx.close();
});

// The parked-drain card's loading placeholder (w-40, 10rem) is 320 px wide at 200% text, wider than the card in a 320 px window. It showed on
// /truck only while the drain request was in flight, so the Settings sweep above caught it now and then; this holds the request to test it.
test("Truck page at 320 px and 200% text: the drain card's loading placeholder stays inside the window", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 320, height: 640 }, colorScheme: "dark" });
  const page = await ctx.newPage();
  await stubApi(page);
  await page.route("**/api/vehicles/*/drain", () => {}); // never answers: the skeleton stays
  await page.goto("/truck");
  await page.addStyleTag({ content: "html { font-size: 200% !important; }" });
  const skeleton = page.getByTestId("drain-skeleton");
  await expect(skeleton).toBeVisible();
  const box = await skeleton.locator("div.h-8").boundingBox();
  expect(box, "the placeholder is laid out").not.toBeNull();
  expect(box!.x + box!.width, "the placeholder's right edge").toBeLessThanOrEqual(320 + 1);
  await ctx.close();
});

// The loaded parked-drain card: its 7 days / 30 days toggle ran past the card and the screen edge at 320 px with 200% text (#1643).
test("Truck page at 320 px and 200% text: the loaded drain card stays inside the window", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 320, height: 640 }, colorScheme: "dark" });
  const page = await ctx.newPage();
  await stubApi(page, { drain: "ok" });
  await page.goto("/truck");
  await page.addStyleTag({ content: "html { font-size: 200% !important; }" });
  const card = page.getByRole("region", { name: "Parked drain" });
  await expect(card.getByRole("tab", { name: "30 days" })).toBeVisible();
  const wide = await card.evaluate((root) =>
    [root, ...root.querySelectorAll<HTMLElement>("*")]
      .filter((el) => el.getBoundingClientRect().right > window.innerWidth + 1 && !el.closest("[data-scroll-x]"))
      .slice(0, 6)
      .map((el) => `${el.tagName.toLowerCase()}.${String(el.className).split(" ").slice(0, 3).join(".")} right=${Math.round(el.getBoundingClientRect().right)} "${(el.textContent || "").trim().slice(0, 24)}"`),
  );
  expect(wide, "elements of the drain card wider than the window").toEqual([]);
  await ctx.close();
});
