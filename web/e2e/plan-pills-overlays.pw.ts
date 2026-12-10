import { expect, test, type Page } from "@playwright/test";
import { DEMO_PLAN, DEMO_PRESETS, stubApi } from "./stub";

// #2530: on a phone the origin, destination and stop pills are placed round what floats over the map (the Chargers chips, the totals card). When the chips
// grow (their "no chargers here" note wraps) after the person has moved the map, the pills are placed again round the new box instead of staying under it.
async function openSaved(page: Page, key: boolean, plan: unknown = DEMO_PLAN, inputs: unknown = DEMO_PRESETS[0].inputs) {
  await stubApi(page, key ? { designPreview: ["plan_v2"] } : {});
  const t = DEMO_PRESETS[0];
  await page.route("**/api/trips/saved", (r) =>
    r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify([{ id: "st-v2", name: t.name, inputs, plan, created_at: "2026-10-17T00:00:00Z", updated_at: "2026-10-17T00:00:00Z" }]) }),
  );
  await page.goto("/trips/plan");
  await page.getByRole("tab", { name: "Saved" }).click();
  await page.getByRole("button", { name: /LA to Las Vegas/ }).click();
  await page.getByRole("tab", { name: "Planner" }).click();
  await expect(page.locator("[data-plan-area='map'] .maplibregl-marker").first()).toBeVisible();
}


const base = DEMO_PLAN.Routes[0];
const wp = (i: number, lat: number, lon: number, arr: number, dep: number) => ({ ...base.Waypoints[1], EntityID: `demo-${i}`, Name: `Sample Charge ${i}`, Latitude: lat, Longitude: lon, ArrivalSoC: arr, DepartureSoC: dep, DistanceFromOriginMeters: i * 60_000 });
const SIX = {
  ...DEMO_PLAN,
  Routes: [{ ...base, Waypoints: [base.Waypoints[0], wp(1, 34.3, -117.9, 20, 60), wp(2, 34.9, -117.0, 0, 100), wp(3, 35.0, -116.6, 30, 30), wp(4, 35.04, -116.55, 25, 70), wp(5, 35.6, -115.8, 12, 85), wp(6, 35.9, -115.4, 18, 55), base.Waypoints[2]] }],
};

type Box = [number, number, number, number];
const hit = (a: Box, b: Box) => a[0] < b[2] && b[0] < a[2] && a[1] < b[3] && b[1] < a[3];

test("phone 393: the pills stay clear of the Chargers chips and the totals card, also after the chips grow on a moved map", async ({ page }) => {
  await page.setViewportSize({ width: 393, height: 852 });
  await openSaved(page, true, SIX);
  const map = page.locator("[data-plan-area='map'] .maplibregl-map").first();
  const overlays = async (): Promise<Box[]> =>
    map.evaluate((el) => {
      const here = el.getBoundingClientRect();
      return Array.from(el.parentElement!.querySelectorAll<HTMLElement>("[data-map-chips], .rivolt-trip-card"))
        .filter((o) => o.getClientRects().length > 0)
        .map((o) => { const r = o.getBoundingClientRect(); return [r.left - here.left, r.top - here.top, r.right - here.left, r.bottom - here.top] as [number, number, number, number]; });
    });
  const pills = async (): Promise<Box[]> => JSON.parse((await map.getAttribute("data-pill-boxes")) ?? "[]");
  // The pills under the overlays, as "pill under overlay" lines: empty once the pills are placed round them.
  const clashes = async () => {
    const os = await overlays();
    const ps = await pills();
    return os.flatMap((o) => ps.filter((p) => hit(p, o)).map((p) => `pill ${p} under overlay ${o}`));
  };
  await expect.poll(async () => (await pills()).length).toBeGreaterThan(0);
  // Polled: the totals card and the chips can still settle (fonts, the sheet's first layout) after the first pills are
  // drawn, and the pills are placed again round the new boxes (#2530). A one-shot check read that first frame.
  await expect.poll(clashes).toEqual([]);
  // The person moves the map (the reframe on a chips resize no longer runs), then the chips grow by two lines.
  const b = (await map.boundingBox())!;
  await page.mouse.move(b.x + b.width / 2, b.y + b.height / 2);
  await page.mouse.down();
  await page.mouse.move(b.x + b.width / 2 + 3, b.y + b.height / 2 + 3, { steps: 6 });
  await page.mouse.up();
  // Grow the chips until they reach 8 px into the highest pill that lies under them.
  const top = Math.min(...(await pills()).map((p) => p[1]));
  await map.evaluate((el, reach) => {
    const chips = el.parentElement!.querySelector<HTMLElement>("[data-map-chips]")!;
    const here = el.getBoundingClientRect();
    const pad = document.createElement("div");
    pad.style.height = `${Math.max(0, reach - (chips.getBoundingClientRect().bottom - here.top))}px`;
    chips.appendChild(pad);
  }, top + 8);
  expect((await overlays()).length).toBeGreaterThan(0);
  await expect.poll(clashes, { message: "pills under an overlay after the chips grew" }).toEqual([]);
});

test("phone 393, sheet at half: the destination label is not under the Chargers panel (the route leaves room above its pin)", async ({ page }) => {
  await page.setViewportSize({ width: 393, height: 852 });
  await openSaved(page, true, SIX);
  await page.getByRole("button", { name: /Trip details/i }).first().click();
  await page.waitForTimeout(1200);
  const map = page.locator("[data-plan-area='map'] .maplibregl-map").first();
  const chips = await map.evaluate((el) => {
    const r = el.parentElement!.querySelector<HTMLElement>("[data-map-chips]")!.getBoundingClientRect();
    const here = el.getBoundingClientRect();
    return [r.left - here.left, r.top - here.top, r.right - here.left, r.bottom - here.top] as [number, number, number, number];
  });
  const boxes: Box[] = JSON.parse((await map.getAttribute("data-pill-boxes")) ?? "[]");
  expect(boxes.length).toBeGreaterThan(1);
  for (const p of boxes) expect(hit(p, chips), `pill ${p} under the chips ${chips}`).toBe(false);
});

// #2538: a street named with a digit first ("49Er Street", no city in the label) is named by the street on the summary line, never by the state behind it,
// and keeps the source's capitalisation.
test("phone 393: a street pick with a digit-first name reads as the street on the summary, not the state", async ({ page }) => {
  await page.setViewportSize({ width: 393, height: 852 });
  const t = DEMO_PRESETS[0];
  await openSaved(page, true, DEMO_PLAN, { ...t.inputs, destination: { lat: 36.17, lon: -115.14, label: "49Er Street, California" } });
  await expect(page.getByText("Los Angeles \u2192 49Er Street").first()).toBeVisible();
  await expect(page.getByText("Los Angeles \u2192 California").first()).toHaveCount(0);
});
