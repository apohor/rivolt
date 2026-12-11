import fs from "node:fs";
import path from "node:path";
import { expect, test } from "@playwright/test";
import { stubApi } from "./stub";

// Theme option (System / Light / Dark): the choice beats the OS, is kept
// per device, and survives a reload without a flash (theme-init.js).
//

const SHOTS = path.join(process.cwd(), "e2e", "__screenshots__");
test.beforeAll(() => fs.mkdirSync(SHOTS, { recursive: true }));

const html = (page: import("@playwright/test").Page) => page.locator("html");

for (const [os, choice, expectLight] of [
  ["light", "dark", false],
  ["dark", "light", true],
  ["light", "system", true],
  ["dark", "system", false],
] as const) {
  test(`settings · OS ${os} · choice ${choice}`, async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, colorScheme: os });
    const page = await ctx.newPage();
    await stubApi(page);
    if (choice !== "system") {
      await page.addInitScript((c) => localStorage.setItem("rivolt.theme", c), choice);
    }
    await page.goto("/settings");
    await expect(page.getByRole("heading", { name: "Appearance" })).toBeVisible();
    if (expectLight) await expect(html(page)).toHaveAttribute("data-theme", "light");
    else await expect(html(page)).not.toHaveAttribute("data-theme", "light");
    await expect(page.locator("main").getByRole("radio", { name: choice === "system" ? "Auto" : choice === "light" ? "Light" : "Dark" })).toHaveAttribute(
      "aria-checked",
      "true",
    );
    await page.waitForTimeout(200);
    await page.screenshot({ path: path.join(SHOTS, `theme-os-${os}-choice-${choice}-settings.png`), fullPage: true });
    await ctx.close();
  });
}

test("choosing Dark under an OS in light sticks across a reload", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, colorScheme: "light" });
  const page = await ctx.newPage();
  await stubApi(page);
  await page.goto("/settings");
  await expect(html(page)).toHaveAttribute("data-theme", "light");
  await page.locator("main").getByRole("radio", { name: "Dark" }).click();
  await expect(html(page)).not.toHaveAttribute("data-theme", "light");
  expect(await page.evaluate(() => localStorage.getItem("rivolt.theme"))).toBe("dark");
  await page.reload();
  // Before React: theme-init.js already honours the choice.
  await expect(html(page)).not.toHaveAttribute("data-theme", "light");
  await page.locator("main").getByRole("radio", { name: "Auto" }).click();
  await expect(html(page)).toHaveAttribute("data-theme", "light");
  expect(await page.evaluate(() => localStorage.getItem("rivolt.theme"))).toBeNull();
  await ctx.close();
});

test("header switch: one tap sets the theme, stays in sync with Settings, fits at 390 px and aA 300 %", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, colorScheme: "light" });
  const page = await ctx.newPage();
  await stubApi(page);
  await page.goto("/settings");
  const sw = page.locator("[data-theme-switch]");
  await expect(sw.getByRole("radio", { name: "Auto" })).toHaveAttribute("aria-checked", "true");
  for (const [name, light] of [["Dark", false], ["Light", true], ["Dark", false]] as const) {
    await sw.getByRole("radio", { name }).click();
    if (light) await expect(html(page)).toHaveAttribute("data-theme", "light");
    else await expect(html(page)).not.toHaveAttribute("data-theme", "light");
    await expect(page.locator("main").getByRole("radio", { name })).toHaveAttribute("aria-checked", "true");
    await page.waitForTimeout(400);
    await page.screenshot({ path: path.join(SHOTS, `theme-header-${name.toLowerCase()}-390.png`) });
  }
  // One tab stop; the arrow keys move the choice.
  await sw.getByRole("radio", { name: "Dark" }).focus();
  await page.keyboard.press("ArrowRight");
  await expect(sw.getByRole("radio", { name: "Auto" })).toBeFocused();
  await expect(sw.getByRole("radio", { name: "Auto" })).toHaveAttribute("aria-checked", "true");
  // Every control inside the viewport, and a 44 px tap row.
  const box = await sw.boundingBox();
  const settings = await page.locator("[data-settings-button]").boundingBox();
  expect(box!.x + box!.width).toBeLessThanOrEqual(settings!.x + 1);
  expect(settings!.x + settings!.width).toBeLessThanOrEqual(390);
  await sw.getByRole("radio", { name: "Auto" }).click();
  await page.screenshot({ path: path.join(SHOTS, "theme-header-auto-390.png") });

  // Safari aA 300 %: about 130 CSS px wide. One button cycles Auto, Light, Dark.
  await page.setViewportSize({ width: 130, height: 700 });
  await expect(sw).toBeHidden();
  const cycle = page.locator("[data-theme-cycle]");
  await expect(cycle).toBeVisible();
  await expect(cycle).toHaveAttribute("aria-label", "Theme: Auto. Switch to Light");
  await cycle.click();
  await expect(html(page)).toHaveAttribute("data-theme", "light");
  await expect(cycle).toHaveAttribute("aria-label", "Theme: Light. Switch to Dark");
  const cb = await cycle.boundingBox();
  const sb = await page.locator("[data-settings-button]").boundingBox();
  expect(cb!.x).toBeGreaterThanOrEqual(0);
  expect(cb!.x + cb!.width).toBeLessThanOrEqual(sb!.x + 1);
  expect(sb!.x + sb!.width).toBeLessThanOrEqual(130);
  await page.screenshot({ path: path.join(SHOTS, "theme-header-cycle-130.png") });
  await ctx.close();
});

// Circular reveal: the toggle plays a view transition when the browser has one and motion is
// allowed; the end state is the same either way.
for (const reduce of [false, true]) {
  test(`header toggle · reduced motion ${reduce} · reveal ${reduce ? "off" : "on when supported"} @webkit`, async ({ browser }) => {
    const ctx = await browser.newContext({
      viewport: { width: 1440, height: 900 },
      colorScheme: "dark",
      reducedMotion: reduce ? "reduce" : "no-preference",
    });
    const page = await ctx.newPage();
    await stubApi(page);
    await page.addInitScript(() => {
      (window as unknown as { __vt: number }).__vt = 0;
      const d = document as unknown as { startViewTransition?: (cb: () => void) => unknown };
      const orig = d.startViewTransition?.bind(document);
      if (orig) {
        d.startViewTransition = (cb) => {
          (window as unknown as { __vt: number }).__vt++;
          return orig(cb);
        };
      }
    });
    await page.goto("/settings");
    await expect(page.getByRole("heading", { name: "Appearance" })).toBeVisible();
    await page.locator("[data-theme-switch]").getByRole("radio", { name: "Light" }).click();
    await expect(html(page)).toHaveAttribute("data-theme", "light");
    const supported = await page.evaluate(() => typeof document.startViewTransition === "function");
    const used = await page.evaluate(() => (window as unknown as { __vt: number }).__vt);
    expect(used).toBe(!reduce && supported ? 1 : 0);
    await page.locator("[data-theme-switch]").getByRole("radio", { name: "Dark" }).click();
    await expect(html(page)).not.toHaveAttribute("data-theme", "light");
    await ctx.close();
  });
}

test("a second tap during the reveal still lands @webkit", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, colorScheme: "dark" });
  const page = await ctx.newPage();
  await stubApi(page);
  await page.goto("/settings");
  const sw = page.locator("[data-theme-switch]");
  // Raw mouse clicks: Playwright's own click waits for the page to receive events, which would hide a dropped tap.
  const at = async (name: string) => {
    const b = (await sw.getByRole("radio", { name }).boundingBox())!;
    return { x: b.x + b.width / 2, y: b.y + b.height / 2 };
  };
  const light = await at("Light");
  const dark = await at("Dark");
  await page.mouse.click(light.x, light.y);
  await page.waitForTimeout(100);
  await page.mouse.click(dark.x, dark.y);
  await page.waitForTimeout(800);
  await expect(html(page)).not.toHaveAttribute("data-theme", "light");
  await expect(sw.getByRole("radio", { name: "Dark" })).toHaveAttribute("aria-checked", "true");
  await ctx.close();
});

test("a press on another control during the reveal only ends it", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, colorScheme: "dark" });
  const page = await ctx.newPage();
  await stubApi(page);
  await page.goto("/settings");
  await page.evaluate(() => {
    const b = document.createElement("button");
    b.id = "probe";
    b.textContent = "probe";
    b.style.cssText = "position:fixed;right:20px;bottom:20px;z-index:10;width:80px;height:40px";
    (window as unknown as { __probe: number }).__probe = 0;
    b.onclick = () => ((window as unknown as { __probe: number }).__probe += 1);
    document.body.appendChild(b);
  });
  const box = (await page.locator("[data-theme-switch]").getByRole("radio", { name: "Light" }).boundingBox())!;
  await page.mouse.click(box.x + 5, box.y + 5);
  await page.waitForTimeout(100);
  const p = (await page.locator("#probe").boundingBox())!;
  await page.mouse.click(p.x + 5, p.y + 5);
  await page.waitForTimeout(700);
  expect(await page.evaluate(() => (window as unknown as { __probe: number }).__probe)).toBe(0);
  await ctx.close();
});
