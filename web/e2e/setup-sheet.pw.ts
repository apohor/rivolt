import { expect, test, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import path from "node:path";
import { stubApi } from "./stub";

const SHOTS = path.join(process.cwd(), "e2e", "__screenshots__");

// The first-run setup sheet (home, electricity price, notifications) for a connected account with no home and no rate. The stub answers every call;
// the writes are recorded so each test can say what was and was not sent.
type Sent = { home: unknown[]; rate: unknown[] };

async function open(page: Page, opts: { homeSet?: boolean; rate?: number; us?: boolean } = {}): Promise<Sent> {
  const { homeSet = false, rate = 0, us = true } = opts;
  const sent: Sent = { home: [], rate: [] };
  // E2E_TILES=<pmtiles url> draws real map tiles (for the owner screenshots); CI leaves it unset and the map is the pin on a blank box.
  await stubApi(page);
  if (process.env.E2E_TILES) {
    // Fonts and elevation come from the same server as the tiles.
    const origin = new URL(process.env.E2E_TILES).origin;
    // The stub's truck sits in open country; for the shots it is at the public sample point (a city, so the tiles show roads).
    await page.addInitScript(() => {
      const f = window.fetch.bind(window);
      window.fetch = async (...a: Parameters<typeof fetch>) => {
        const res = await f(...a);
        const url = typeof a[0] === "string" ? a[0] : a[0] instanceof Request ? a[0].url : String(a[0]);
        if (!/\/api\/state\/[^/?]+$/.test(url)) return res;
        const j = await res.clone().json();
        return new Response(JSON.stringify({ ...j, latitude: 30.2672, longitude: -97.7431 }), { status: res.status, headers: res.headers });
      };
    });
    await page.route("**/api/maps/{glyphs,dem,tiles}/**", async (r) => {
      const range = r.request().headers()["range"];
      const res = await fetch(origin + new URL(r.request().url()).pathname, range ? { headers: { range } } : {});
      await r.fulfill({ status: res.status, body: Buffer.from(await res.arrayBuffer()), contentType: res.headers.get("content-type") ?? "application/octet-stream", headers: { "content-range": res.headers.get("content-range") ?? "", "accept-ranges": "bytes", etag: res.headers.get("etag") ?? "" } });
    });
  }
  let home: Record<string, unknown> = homeSet ? { set: true, latitude: 40, longitude: -100, label: "Home", address: "Main St, Texas" } : { set: false, latitude: 0, longitude: 0, label: "" };
  let charging: Record<string, unknown> = { home_price_per_kwh: rate, home_currency: "USD", home_price_source: rate > 0 ? "user" : "", gas_price_per_gallon: 4, comparison_mpg: 20 };
  await page.route("**/api/settings/home-location", async (r) => {
    if (r.request().method() === "PUT") {
      home = { ...JSON.parse(r.request().postData() ?? "{}") };
      sent.home.push(home);
    }
    await r.fulfill({ json: home });
  });
  await page.route("**/api/settings/home-location/place", (r) => r.fulfill({ json: us ? { name: "Main St", country_code: "US", admin1: "Texas" } : { name: "Hauptstrasse", country_code: "DE", admin1: "Bayern" } }));
  await page.route("**/api/settings/charging/", async (r) => {
    if (r.request().method() === "PATCH") {
      const body = JSON.parse(r.request().postData() ?? "{}");
      sent.rate.push(body);
      charging = { ...charging, ...body, home_price_source: body.home_price_source ?? "user" };
    }
    await r.fulfill({ json: charging });
  });
  await page.route("**/api/settings/charging/state-price*", (r) =>
    us
      ? r.fulfill({ json: { state: "TX", name: "Texas", price_per_kwh: 0.1603, currency: "USD", source: { name: "EIA", url: "https://www.eia.gov/", period: "2026 Jan-Aug", released: "2026-11-24", checked: "2026-12-01" } } })
      : r.fulfill({ status: 404, json: { error: "none" } }),
  );
  await page.route("**/api/settings/rivian-receipts", (r) => r.fulfill({ json: { opt_in: false, available: false } }));
  await page.goto("/");
  return sent;
}

const sheet = (page: Page) => page.getByRole("dialog", { name: "Set up Rivolt" });
const skip = (page: Page) => sheet(page).getByRole("button", { name: /^(Not now|Next)$/ });

for (const theme of ["dark", "light"] as const) {
  for (const [label, w, h] of [["phone", 393, 852], ["desktop", 1440, 900]] as const) {
    test(`setup sheet: home from the truck, the state average, then notifications · ${label} · ${theme}`, async ({ browser }) => {
      const ctx = await browser.newContext({ viewport: { width: w, height: h }, colorScheme: theme });
      const page = await ctx.newPage();
      await page.addInitScript((t) => localStorage.setItem("rivolt.theme", t), theme);
      const sent = await open(page);
      await expect(sheet(page)).toBeVisible();
      await expect(sheet(page)).toContainText("Step 1 of 3");
      await expect(sheet(page).locator("[data-setup-place]")).toHaveText("Main St, Texas");
      expect(sent.home, "nothing is saved before the button").toEqual([]);
      if (process.env.E2E_TILES) await page.waitForTimeout(4000); // the tiles load before the capture
      await page.screenshot({ path: path.join(SHOTS, `setup-1-home-${label}-${theme}.png`) });
      await sheet(page).getByRole("button", { name: "Set home here" }).click();
      expect(sent.home).toHaveLength(1);
      expect(sent.home[0]).toMatchObject({ set: true, source: "truck", label: "Home" });

      await expect(sheet(page)).toContainText("Step 2 of 3");
      const offer = sheet(page).locator("[data-setup-state-price]");
      await expect(offer).toContainText("$0.160/kWh");
      await expect(offer).toContainText("estimated");
      await page.screenshot({ path: path.join(SHOTS, `setup-2-price-${label}-${theme}.png`) });
      await sheet(page).getByRole("button", { name: "Use $0.160/kWh" }).click();
      expect(sent.rate).toEqual([{ home_price_per_kwh: 0.1603, home_price_source: "state_average" }]);

      await expect(sheet(page)).toContainText("Step 3 of 3");
      await page.screenshot({ path: path.join(SHOTS, `setup-3-notify-${label}-${theme}.png`) });
      expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1)).toBe(false);
      const ax = await new AxeBuilder({ page }).include("[data-setup-sheet]").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).exclude(".maplibregl-map").analyze();
      expect(ax.violations.map((v) => v.id)).toEqual([]);
      await skip(page).click();
      await expect(sheet(page)).toHaveCount(0);
      await page.reload();
      await expect(page.locator("main, #root").first()).toBeVisible();
      await expect(sheet(page)).toHaveCount(0);
      await ctx.close();
    });
  }
}

test("setup sheet phone: every step skips, nothing is saved, and it does not come back", async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 393, height: 852 } });
  const page = await ctx.newPage();
  const sent = await open(page);
  await expect(sheet(page)).toBeVisible();
  await skip(page).click();
  await expect(sheet(page)).toContainText("Step 2 of 3");
  await skip(page).click();
  await expect(sheet(page)).toContainText("Step 3 of 3");
  await skip(page).click();
  await expect(sheet(page)).toHaveCount(0);
  expect(sent).toEqual({ home: [], rate: [] });
  await page.reload();
  await expect(sheet(page)).toHaveCount(0);
  await ctx.close();
});

test("setup sheet: Close leaves it for good, and the app is there behind it", async ({ page }) => {
  const sent = await open(page);
  await expect(sheet(page)).toBeVisible();
  await sheet(page).getByRole("button", { name: "Close" }).click();
  await expect(sheet(page)).toHaveCount(0);
  await page.reload();
  await expect(sheet(page)).toHaveCount(0);
  expect(sent).toEqual({ home: [], rate: [] });
});

test("setup sheet: outside the US there is no state average, only a typed rate, saved as the user's own", async ({ page }) => {
  const sent = await open(page, { homeSet: true, us: false });
  await expect(sheet(page)).toBeVisible();
  await sheet(page).getByRole("button", { name: "Next" }).click(); // home is already set
  await expect(sheet(page).locator("[data-setup-state-price]")).toHaveCount(0);
  await sheet(page).getByLabel("Price per kWh (USD)").fill("0.31");
  await sheet(page).getByRole("button", { name: "Save rate" }).click();
  expect(sent.rate).toEqual([{ home_price_per_kwh: 0.31 }]);
});

test("setup sheet: an account with a home and a rate never sees it", async ({ page }) => {
  await open(page, { homeSet: true, rate: 0.15 });
  await expect(page.getByRole("heading", { name: "Now" }).or(page.getByTestId("now-month")).first()).toBeVisible();
  await expect(sheet(page)).toHaveCount(0);
});
