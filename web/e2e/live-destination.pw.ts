import fs from "node:fs";
import path from "node:path";
import { expect, test } from "@playwright/test";
import { stubApi, VEHICLE_ID, vehicleState, type NowScenario, type StubOptions } from "./stub";

// While driving, the Live page's map shows where the truck's navigation is going (a pin and the planned route) and a row
// "To {name}: {n} mi left, arrive {time}". It follows the endpoint's own answer (404 = off for the account), not a design key.
// No trip, or off, is the Live page users have today.
const SHOTS = path.join(process.cwd(), "e2e", "__screenshots__");
test.beforeAll(() => fs.mkdirSync(SHOTS, { recursive: true }));

const FULL = JSON.parse(fs.readFileSync(path.join(process.cwd(), "..", "ios", "RivoltTests", "Fixtures", "state_full.json"), "utf8"));
async function stub(page: import("@playwright/test").Page, scenario: NowScenario, opts: StubOptions) {
  await stubApi(page, { scenario, liveSamples: true, ...opts });
  const state = { ...FULL, ...vehicleState(scenario) };
  await page.route(`**/api/state/${VEHICLE_ID}`, (r) => r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(state) }));
}

// The page's timers run on Playwright's clock (stubApi pins it), so a test that waits on the 5 s live-destination poll
// steps the clock one poll at a time instead of waiting it out: a few seconds a test instead of 20 to 26.
const POLL_MS = 5_000;
async function stepUntil(page: import("@playwright/test").Page, done: () => boolean | Promise<boolean>, what: string) {
  for (let i = 0; i < 20 && !(await done()); i++) {
    await page.clock.fastForward(POLL_MS);
    // Lets the request the poll started reach the route and its answer render.
    await page.waitForTimeout(150);
  }
  expect(await done(), what).toBe(true);
}
const shown = async (page: import("@playwright/test").Page) => (await page.getByTestId("live-destination").count()) > 0;

test("a trip: the row says where, how far and when; the pin is on the map", async ({ page }) => {
  await stub(page, "driving", { designPreview: ["live_v2", "live_destination"], liveDestination: "trip" });
  await page.goto("/live");
  await expect(page.getByTestId("live-drive-map")).toBeVisible();
  await expect(page.getByTestId("live-destination")).toContainText(/^To Test Depot: 12 mi left, arrive \d{1,2}:\d{2}/);
  await expect(page.getByTitle("Destination: Test Depot")).toBeVisible();
});

test("the map keeps the truck and the pin in frame when the truck moves out of the first view", async ({ page }) => {
  test.setTimeout(90_000);
  await stub(page, "driving", { designPreview: ["live_v2", "live_destination"], liveDestination: "trip" });
  // The long trail is served first and the truck moves after it, so the trail is in place when the camera decides how to refit.
  let trailMoved = false;
  let moved = false;
  let served = 0;
  // The second batch: the truck far beyond the pin, on a trail that began a long way back (26 degrees of latitude, against 6 between the truck and the pin).
  const at = { latitude: 46, longitude: -108 };
  await page.route(`**/api/state/${VEHICLE_ID}`, (r) =>
    moved ? (served |= 1, r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ ...FULL, ...vehicleState("driving"), ...at }) })) : r.fallback());
  await page.route("**/api/samples*", (r) => {
    if (!trailMoved) return r.fallback();
    served |= 2;
    const rows = Array.from({ length: 30 }, (_, i) => ({
      VehicleID: VEHICLE_ID, At: new Date(Date.now() - (30 - i) * 20_000).toISOString(), BatteryLevelPct: 50, RangeMi: 200, OdometerMi: 1000, ChargeLimitPct: 80,
      Lat: 20 + (i / 29) * (at.latitude - 20), Lon: -102 + (i / 29) * (at.longitude + 102), SpeedMph: 45, ShiftState: "D", ChargingState: "", ChargerPowerKW: 0, Source: "live",
    }));
    return r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(rows) });
  });
  await page.goto("/live");
  const map = page.getByTestId("live-drive-map");
  await expect(page.getByTitle("Destination: Test Depot")).toBeVisible();
  trailMoved = true;
  await expect.poll(() => served & 2, { timeout: 40_000, intervals: [500] }).toBe(2);
  await page.waitForTimeout(1000);
  moved = true;
  const centre = async (title: string) => {
    const b = (await page.getByTitle(title).boundingBox())!;
    return { x: b.x + b.width / 2, y: b.y + b.height / 2 };
  };
  const state = async () => {
    const box = (await map.boundingBox())!;
    const t = await centre("Truck"), d = await centre("Destination: Test Depot");
    const inside = (p: { x: number; y: number }) => p.x >= box.x && p.x <= box.x + box.width && p.y >= box.y && p.y <= box.y + box.height;
    // Both in view, and apart by a good part of the map: not squeezed together by a zoom that takes in the whole trail.
    return inside(t) && inside(d) && Math.hypot(t.x - d.x, t.y - d.y) > 0.3 * Math.min(box.width, box.height) ? "framed" : "not framed";
  };
  // Both reads of the second batch have landed (the page asks every few seconds), then the camera has had its time.
  await expect.poll(() => served, { timeout: 40_000, intervals: [500] }).toBe(3);
  await page.waitForTimeout(2000);
  await expect.poll(state, { timeout: 10_000, intervals: [500] }).toBe("framed");
});

test("the row follows the distance unit", async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem("rivolt.preferences.v1", JSON.stringify({ distanceUnit: "km" })));
  await stub(page, "driving", { designPreview: ["live_v2", "live_destination"], liveDestination: "trip" });
  await page.goto("/live");
  await expect(page.getByTestId("live-destination")).toContainText("20 km left");
  await expect(page.getByTestId("live-destination")).not.toContainText(" mi");
});

test("no trip (204): no row and no pin", async ({ page }) => {
  await stub(page, "driving", { designPreview: ["live_v2", "live_destination"], liveDestination: "none" });
  await page.goto("/live");
  await expect(page.getByTestId("live-drive-map")).toBeVisible();
  await page.waitForTimeout(800);
  await expect(page.getByTestId("live-destination")).toHaveCount(0);
  await expect(page.getByTitle(/^Destination:/)).toHaveCount(0);
});

test("feature off for the account (404): no row, and it asks once", async ({ page }) => {
  let asked = 0;
  page.on("request", (r) => { if (r.url().includes("/api/live-destination/")) asked++; });
  await stub(page, "driving", { designPreview: ["live_v2", "live_destination"] });
  await page.goto("/live");
  await expect(page.getByTestId("live-drive-map")).toBeVisible();
  await page.waitForTimeout(1500);
  await expect(page.getByTestId("live-destination")).toHaveCount(0);
  expect(asked).toBe(1);
});

test("no design keys at all: a trip still shows its row and map", async ({ page }) => {
  await stub(page, "driving", { designPreview: [], liveDestination: "trip" });
  await page.goto("/live");
  await expect(page.getByTestId("live-destination")).toContainText(/^To Test Depot: 12 mi left/);
  await expect(page.getByTestId("live-drive-map")).toBeVisible();
});

test("no design keys, feature off: no map, and it asks once", async ({ page }) => {
  let asked = 0;
  let sampled = 0;
  page.on("request", (r) => {
    if (r.url().includes("/api/live-destination/")) asked++;
    if (r.url().includes("/api/samples")) sampled++;
  });
  await stub(page, "driving", { designPreview: [] });
  await page.goto("/live");
  await expect(page.getByText("Max speed")).toBeVisible();
  await page.waitForTimeout(1500);
  await expect(page.getByTestId("live-drive-map")).toHaveCount(0);
  await expect(page.getByTestId("live-destination")).toHaveCount(0);
  expect(asked).toBe(1);
  // Nothing is drawn, so the trail is not fetched either.
  expect(sampled).toBe(0);
});

test("no design keys, no trip (204): no map", async ({ page }) => {
  await stub(page, "driving", { designPreview: [], liveDestination: "none" });
  await page.goto("/live");
  await page.waitForTimeout(1000);
  await expect(page.getByTestId("live-drive-map")).toHaveCount(0);
});

for (const [w, h] of [[393, 852], [1280, 900]] as const) {
  test(`shot live destination ${w}`, async ({ page }) => {
    await page.setViewportSize({ width: w, height: h });
    await stub(page, "driving", { designPreview: ["live_v2", "live_destination"], liveDestination: "trip" });
    await page.goto("/live");
    await expect(page.getByTestId("live-destination")).toBeVisible();
    await page.waitForTimeout(1500);
    await page.getByTestId("live-drive-map").scrollIntoViewIfNeeded();
    await page.getByTestId("live-drive-map").screenshot({ path: path.join(SHOTS, `live-destination-${w}.png`) });
  });
}

test("no drive record yet (live-drive 204): the row and the pin are still there", async ({ page }) => {
  await stub(page, "driving", { designPreview: ["live_v2", "live_destination"], liveDestination: "trip" });
  await page.route(`**/api/live-drive/${VEHICLE_ID}`, (r) => r.fulfill({ status: 204 }));
  await page.goto("/live");
  await expect(page.getByTestId("live-destination")).toContainText(/^To Test Depot: 12 mi left/);
  await expect(page.getByTitle("Destination: Test Depot")).toBeVisible();
  // The map is up, so the "waiting" line goes.
  await expect(page.getByText(/waiting for first frame/)).toHaveCount(0);
});

test("three failed reads in a row drop the trip; the next good read brings it back", async ({ page }) => {
  test.setTimeout(90_000);
  await stub(page, "driving", { designPreview: ["live_v2", "live_destination"], liveDestination: "trip" });
  let n = 0;
  await page.route(`**/api/live-destination/${VEHICLE_ID}`, (r) => {
    n++;
    if (n === 1 || n >= 6) return r.fulfill({ json: { name: "Test Depot", lat: 40.3, lon: -100.45, eta: new Date(Date.now() + 1_500_000).toISOString(), miles_left: 12.4, route: "_srtkA~lyh~D_cmA~hbE_etB~s`B", route_precision: 6 } });
    return r.fulfill({ status: 503, json: { error: "try again" } });
  });
  await page.goto("/live");
  await expect(page.getByTestId("live-destination")).toBeVisible();
  // Reads 2 and 3 failed: still shown. Read 4 is the third in a row.
  await stepUntil(page, () => n >= 3, "reads 2 and 3 asked");
  await expect(page.getByTestId("live-destination")).toBeVisible();
  await stepUntil(page, async () => !(await shown(page)), "the trip dropped after three failed reads");
  expect(n).toBeGreaterThanOrEqual(4);
  await stepUntil(page, () => shown(page), "the trip back after a good read");
  await expect(page.getByTestId("live-destination")).toBeVisible();
});

test("feature off: the waiting card keeps its line and draws no map", async ({ page }) => {
  await stub(page, "driving", { designPreview: ["live_v2"] });
  await page.route(`**/api/live-drive/${VEHICLE_ID}`, (r) => r.fulfill({ status: 204 }));
  await page.goto("/live");
  await expect(page.getByText(/waiting for first frame/)).toBeVisible();
  await page.waitForTimeout(800);
  await expect(page.getByTestId("live-drive-map")).toHaveCount(0);
});

test("a 429 is not off: the trip stays and it keeps asking", async ({ page }) => {
  test.setTimeout(90_000);
  await stub(page, "driving", { designPreview: ["live_v2", "live_destination"], liveDestination: "trip" });
  let n = 0;
  await page.route(`**/api/live-destination/${VEHICLE_ID}`, (r) => {
    n++;
    if (n === 2 || n === 3) return r.fulfill({ status: 429, json: { error: "slow down" } });
    return r.fulfill({ json: { name: "Test Depot", lat: 40.3, lon: -100.45, eta: new Date(Date.now() + 1_500_000).toISOString(), miles_left: 12.4, route: "_srtkA~lyh~D_cmA~hbE_etB~s`B", route_precision: 6 } });
  });
  await page.goto("/live");
  await expect(page.getByTestId("live-destination")).toBeVisible();
  await stepUntil(page, () => n >= 5, "five reads, two of them 429");
  await expect(page.getByTestId("live-destination")).toBeVisible();
});
