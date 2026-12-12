import fs from "node:fs";
import path from "node:path";
import { expect, test, type Page } from "@playwright/test";
import { e2eNow } from "./clock";
import { VEHICLE_ID, stubApi } from "./stub";

// The planner's From row starts from the server's answer to GET /api/trips/start/{id}: a recent fix is the truck's position, an old fix the
// truck has not driven away from is where it was parked (said so, with when it was last seen), and no answer leaves the row for a place.
const SHOTS = process.env.PLAN_START_SHOTS || path.join(process.cwd(), "e2e", "__screenshots__");
test.beforeAll(() => fs.mkdirSync(SHOTS, { recursive: true }));

const j = (b: unknown) => ({ status: 200, contentType: "application/json", body: JSON.stringify(b) });
const ago = (h: number) => new Date(e2eNow() - h * 3_600_000).toISOString();
const CASES = {
  fresh: { position: { lat: 41.2, lon: -101.3, soc: 66, at: ago(1) } },
  parked: { position: { lat: 41.2, lon: -101.3, soc: 66, at: ago(74), last_known: true } },
  none: { position: null },
};

async function open(page: Page, answer: unknown, width: number, scheme: "light" | "dark") {
  await page.setViewportSize({ width, height: width < 500 ? 852 : 900 });
  await page.emulateMedia({ colorScheme: scheme });
  await stubApi(page, { parkedPlace: "away" });
  await page.route("**/api/vehicles/owned", (r) => r.fulfill(j({ vehicles: [{ id: "v-db-1", rivian_vehicle_id: VEHICLE_ID, display_name: "Sample", model: "R1T", pack_kwh: 135 }] })));
  const asked: string[] = [];
  await page.route("**/api/trips/start/**", (r) => { asked.push(new URL(r.request().url()).pathname); return r.fulfill(j(answer)); });
  await page.goto("/trips/plan");
  await expect.poll(() => asked).toEqual([`/api/trips/start/${VEHICLE_ID}`]);
}

for (const width of [393, 1440]) {
  test(`From row on a ${width < 500 ? "phone" : "desktop"}: where the truck was parked, last seen 3 d ago · ${width}`, async ({ page }) => {
    await open(page, CASES.parked, width, width < 500 ? "dark" : "light");
    const from = page.getByRole("group", { name: "From" });
    await expect(from).toContainText("Parked truck, last seen 3 d ago");
    await page.screenshot({ path: path.join(SHOTS, `plan-start-parked-${width}.png`) });
  });
}

test("From row: a recent fix is the truck's position", async ({ page }) => {
  await open(page, CASES.fresh, 1440, "light");
  const from = page.getByRole("group", { name: "From" });
  await expect(from).toContainText("Current vehicle position");
  await expect(from).not.toContainText("Parked truck");
});

test("From row: no start leaves the row for a place", async ({ page }) => {
  await open(page, CASES.none, 1440, "light");
  const from = page.getByRole("group", { name: "From" });
  await expect(from.getByRole("textbox", { name: /From/ })).toBeVisible();
  await expect(from).not.toContainText(/Current vehicle position|Parked truck/);
});
