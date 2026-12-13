// Contract-shaped, obviously fake API stubs for the e2e harness. No
// real coordinates, addresses or owner figures: the "home" is a point
// in an empty field and every name is generic.

import type { Page, Route } from "@playwright/test";
import { ledgerMonthFixture, ledgerSummaryFixture, currentMonth } from "../src/lib/ledger";
import { e2eNow, pinClock } from "./clock";
import { filterUsers, type UserFilter } from "../src/lib/adminUsers";
import type { AdminUserRow } from "../src/lib/api";
import { parkedSeriesFixture, type ParkedCase } from "./parkedSeriesFixture";

export const VEHICLE_ID = "veh-sample-1";
const HOME = { latitude: 40.0, longitude: -100.0 };

export type NowScenario = "parked" | "charging" | "driving" | "asleep" | "offline" | "stale";

function iso(msAgo: number): string {
  return new Date(e2eNow() - msAgo).toISOString();
}

export function vehicleState(s: NowScenario): Record<string, unknown> {
  const base: Record<string, unknown> = {
    at: iso(8_000),
    vehicle_id: VEHICLE_ID,
    battery_level_pct: 64,
    distance_to_empty: 300,
    odometer_km: 20_000,
    gear: "P",
    charger_state: "",
    charger_status: "chrgr_sts_not_connected",
    charger_power_kw: 0,
    charge_target_pct: 80,
    // Home-ish by default so "Parked at home" renders.
    latitude: HOME.latitude,
    longitude: HOME.longitude,
    speed_kph: 0,
    power_state: "ready",
    cabin_temp_c: 28.6,
    tire_pressure_fl_bar: 2.9,
    tire_pressure_fr_bar: 2.9,
    tire_pressure_rl_bar: 2.8,
    tire_pressure_rr_bar: 2.9,
    ota_current_version: "2026.00.0",
    ota_available_version: "",
  };
  switch (s) {
    case "charging":
      return {
        ...base,
        battery_level_pct: 52,
        charger_state: "charging_active",
        charger_status: "chrgr_sts_connected_charging",
        charger_power_kw: 11,
        charge_target_pct: 80,
      };
    case "driving":
      return { ...base, gear: "D", drive_mode: "sport", speed_kph: 88, battery_level_pct: 58, latitude: 40.2, longitude: -100.3 };
    case "asleep":
      return { ...base, power_state: "sleep", at: iso(4 * 60_000), battery_level_pct: 71 };
    case "stale":
      // A parked truck whose last frame is 6 min old (e.g. a frozen replay).
      return { ...base, at: iso(6 * 60_000) };
    case "offline":
      return { ...base, at: iso(3 * 3_600_000), battery_level_pct: 47, latitude: 40.4, longitude: -100.1 };
    default:
      return base;
  }
}

const drive = (n: number, daysAgo: number, mi: number, o: Record<string, unknown> = {}) => ({
  ID: `drive-${n}`,
  VehicleID: VEHICLE_ID,
  StartedAt: iso(daysAgo * 86_400_000 + 3_600_000),
  EndedAt: iso(daysAgo * 86_400_000 + 3_000_000),
  StartSoCPct: 70,
  EndSoCPct: 66,
  StartOdometerMi: 1000 + n * 10,
  EndOdometerMi: 1000 + n * 10 + mi,
  DistanceMi: mi,
  StartLat: HOME.latitude,
  StartLon: HOME.longitude,
  EndLat: 40.3,
  EndLon: -100.2,
  MaxSpeedMph: 60,
  AvgSpeedMph: 35,
  EnergyUsedKWh: mi * 0.4,
  Source: "live",
  estimated_cost: mi * 0.04,
  estimated_currency: "USD",
  ...o,
});

const charge = (n: number, daysAgo: number, o: Record<string, unknown> = {}) => ({
  ID: `charge-${n}`,
  VehicleID: VEHICLE_ID,
  StartedAt: iso(daysAgo * 86_400_000 + 7_200_000),
  EndedAt: iso(daysAgo * 86_400_000),
  StartSoCPct: 30,
  EndSoCPct: 80,
  EnergyAddedKWh: 40,
  MilesAdded: 120,
  MaxPowerKW: 11,
  AvgPowerKW: 10,
  FinalState: "charging_complete",
  Lat: HOME.latitude,
  Lon: HOME.longitude,
  Source: "live",
  Cost: 4.4,
  Currency: "USD",
  PricePerKWh: 0.11,
  CostSource: "home_rate",
  ...o,
});

// Sample preset trips served by GET /api/demo/trips (synthetic, not real roads).
export const DEMO_PRESETS = [
  {
    id: "la-vegas",
    name: "LA to Las Vegas",
    inputs: {
      origin: { lat: 34.05, lon: -118.24, label: "Los Angeles" },
      destination: { lat: 36.17, lon: -115.14, label: "Las Vegas" },
      extra_stops: [],
      starting_soc: "90",
      target_soc: "20",
    },
    summary: { distance_mi: 270, duration_min: 245, charge_stops: 1, arrival_soc_pct: 24 },
  },
  {
    id: "la-san-diego",
    name: "LA to San Diego",
    inputs: {
      origin: { lat: 34.05, lon: -118.24, label: "Los Angeles" },
      destination: { lat: 32.72, lon: -117.16, label: "San Diego" },
      extra_stops: [],
      starting_soc: "80",
      target_soc: "20",
    },
    summary: { distance_mi: 120, duration_min: 120, charge_stops: 0, arrival_soc_pct: 52 },
  },
];

export const DEMO_PLAN = {
  Status: "OK",
  ChargeStationsAvailable: true,
  SoCBelowLimit: false,
  Routes: [
    {
      DestinationReached: true,
      TotalChargingDurationSec: 1500,
      TotalDriveDurationSec: 13200,
      TotalTripDurationSec: 14700,
      TotalDriveDistanceMeters: 434500,
      ArrivalSoC: 24,
      ArrivalReachableMeters: 90000,
      EnergyConsumptionKWh: 118,
      BatteryEmptyToDestMeters: 0,
      BatteryEmptyLat: 0,
      BatteryEmptyLon: 0,
      RouteResponseRaw: null,
      Waypoints: [
        { WaypointType: "origin", EntityID: "", Name: "Los Angeles", Latitude: 34.05, Longitude: -118.24, MaxPowerKW: 0, ChargeDurationSec: 0, ArrivalSoC: 90, DepartureSoC: 90, ArrivalReachableMeters: 0, DepartureReachableMeters: 0, AdapterRequired: false, DistanceFromOriginMeters: 0 },
        { WaypointType: "charger", EntityID: "demo-1", Name: "Sample Fast Charge, Barstow", Latitude: 34.9, Longitude: -117.02, MaxPowerKW: 200, ChargeDurationSec: 1500, ArrivalSoC: 38, DepartureSoC: 65, ArrivalReachableMeters: 0, DepartureReachableMeters: 0, AdapterRequired: false, DistanceFromOriginMeters: 215000 },
        { WaypointType: "destination", EntityID: "", Name: "Las Vegas", Latitude: 36.17, Longitude: -115.14, MaxPowerKW: 0, ChargeDurationSec: 0, ArrivalSoC: 24, DepartureSoC: 24, ArrivalReachableMeters: 0, DepartureReachableMeters: 0, AdapterRequired: false, DistanceFromOriginMeters: 434500 },
      ],
    },
  ],
  costs: [
    {
      currency: "USD", dcfc_spend_low: 14.4, dcfc_spend_high: 14.4, priced_stops: 1, unpriced_stops: 0, estimate_basis: "observed",
      home_equivalent: 13, gas_equivalent: 52, gas_price_per_gallon: 4.5, gas_mpg: 25, home_rate_used: 0.11,
      breakdown: [
        {
          network_slug: "electrify-america", network_name: "Electrify America", charger_name: "Sample Fast Charge, Barstow", energy_kwh: 24,
          price: { basis: "observed", per_kwh_low: 0.6, per_kwh_high: 0.6, source: "DCFC Tracker", source_url: "https://dcfctracker.com/reports/electrify-america", observed_month: "2026-10", label: "Typical price seen by DCFC Tracker, Oct 2026. The price at the charger may differ." },
          cost_low: 14.4, cost_high: 14.4,
        },
      ],
    },
  ],
};

export type RivianState = "ok" | "mfa" | "reauth" | "disconnected" | "backend-down" | "paused";

export type DrainMode = "absent" | "ok" | "insufficient";

export type StubOptions = {
  // No basemap archive configured (tiles.url empty).
  noTiles?: boolean;
  // Real basemap for design screenshots: an absolute pmtiles URL (e.g. preview's).
  tilesUrl?: string;
  // features.signup_enabled=false (RIVOLT_SIGNUP_DISABLED).
  signupDisabled?: boolean;
  // GET /api/vehicles/{id}/drain: sufficient, thin data, or 404.
  drain?: DrainMode;
  rivian?: RivianState;
  // Serve GET /api/vehicles/{id}/now (replay connection).
  nowEndpoint?: boolean;
  // /now says access: "refused" on a live connection (Rivian refuses the account this truck); needs nowEndpoint.
  accessRefused?: boolean;
  // The state frame has no position, so the Now card has no map slot and shows the picture.
  noFix?: boolean;
  // Serve GET /api/demo (public sample truck).
  demo?: boolean;
  // Standalone demo deployment: features.demo_only + app_url in /api/config.
  demoOnly?: boolean;
  scenario?: NowScenario;
  signedIn?: boolean;
  landing?: boolean;
  admin?: boolean;
  // GET /api/live-destination: "trip" = a trip to a made-up place (a short polyline6 line, 12.4 mi left), "none" = 204, omitted = 404 (feature off).
  liveDestination?: "trip" | "none";
  // features.design_preview keys (RIVOLT_DESIGN_PREVIEW); omitted = [].
  designPreview?: string[] | null;
  // features.history_import (RIVOLT_HISTORY_IMPORT).
  historyImport?: boolean;
  // features.trip_share (RIVOLT_TRIP_SHARE).
  tripShare?: boolean;
  // Live v2: an open charge row (charging_active) and samples that look like a charge in progress (battery climbing, pack temperature)
  // or a drive in progress (the position moving), so the Live page's graph and map have something to draw.
  liveSamples?: boolean;
  // A charge in progress for the Now card's graph (charging scenario): minutes since plug-in, the battery and the charger's power over those
  // minutes, and what the state says now. Overrides the state, the open charge row, /now's charge and the samples.
  // pack: the stored pack temperature (C) m minutes in; null leaves it out of the row (a car that slept); unset is a flat 30.
  chargeCase?: { elapsedMin: number; soc: (m: number) => number; kw: (m: number) => number; targetPct?: number; pack?: (m: number) => number | null };
  // A drive in progress for the Now card's graph (driving scenario): minutes since it began, the speed (mph) and the battery over those minutes.
  // Overrides the live-drive start and the samples; the state says the last values.
  driveCase?: { elapsedMin: number; mph: (m: number) => number; soc: (m: number) => number };
  // GET /api/vehicles/{id}/parked-series for the Now card's graph (design key now_parked_graph); absent answers 404.
  parkedCase?: ParkedCase;
  // Hold the parked-series answer this long (ms), for the chip that waits for it.
  parkedDelayMs?: number;
  // /now's failed sleeps in the last 6 h; 3 or more shows the wake-up alert under the Now card.
  failedSleeps6h?: number;
  // Where the parked truck is for the Now card's place line: at home (default), away from it, or with no home saved.
  parkedPlace?: "home" | "away" | "unknown";
};

export async function stubApi(page: Page, opts: StubOptions = {}) {
  // A live run (E2E_LIVE_URL, the rc smoke against preview) uses the real backend: stub nothing.
  if (process.env.E2E_LIVE_URL) return;
  const { failedSleeps6h = 0, scenario = "parked", signedIn = true, landing = false, admin = true, noTiles = false, tilesUrl = "", signupDisabled = false, rivian = "ok", nowEndpoint = false, demo = false, demoOnly = false, drain = "absent", historyImport = false, tripShare = false, designPreview = [], liveSamples = false, liveDestination, chargeCase, driveCase, parkedCase, parkedDelayMs = 0, parkedPlace = "home", noFix = false, accessRefused = false } = opts;
  // The parked-series answer; the state and the /now snapshot take their battery and parked time from it, so the card never contradicts itself.
  const parkedFix = parkedCase && parkedCase !== "gone" ? parkedSeriesFixture(parkedCase) : null;
  const month = currentMonth(new Date(e2eNow()));
  const json = (route: Route, body: unknown, status = 200) =>
    route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) });
  // STUB_NOW pins the page's clock to the fixtures' now (no-op otherwise).
  await pinClock(page);

  // No service worker in the harness: once it controls the page, requests the
  // page makes go through it and WebKit does not hand them to page.route, so
  // the stubbed API never answered ("checking…" forever). The app treats the
  // worker as a progressive enhancement, so the specs lose nothing.
  await page.addInitScript(() => {
    try {
      if (navigator.serviceWorker) navigator.serviceWorker.register = () => new Promise(() => {});
    } catch {
      /* no service worker support */
    }
  });
  await page.route("**/api/**", async (route) => {
    const url = new URL(route.request().url());
    const p = url.pathname;
    // Absolute remote URLs (the real basemap in design screenshots) pass through.
    if (url.hostname !== "localhost" && url.hostname !== "127.0.0.1") {
      // preview sends duplicate CORS headers, so fetch it here and re-serve with one.
      const cors = { "access-control-allow-origin": "*", "access-control-allow-headers": "range, if-match, if-none-match", "access-control-expose-headers": "content-range, content-length, etag" };
      if (route.request().method() === "OPTIONS") return route.fulfill({ status: 204, headers: cors });
      // The pass-through outlives a fast test: once the test (and its context) has ended,
      // route.fetch/fulfill reject with "Test ended" and, unhandled, fail the shard after all
      // specs passed. Nobody is waiting for the answer by then, so swallow that.
      try {
        const r = await route.fetch();
        return await route.fulfill({ status: r.status(), headers: { ...r.headers(), ...cors, "access-control-allow-origin": "*" }, body: await r.body() });
      } catch {
        return route.abort().catch(() => {});
      }
    }
    if (p === "/api/auth/me") {
      return signedIn
        ? json(route, { user_id: "u-sample", username: "sample@example.com", role: admin ? "admin" : "user" })
        : json(route, { error: "unauthenticated" }, 401);
    }
    if (p === "/api/config") {
      return json(route, {
        features: { trip_planner_enabled: true, landing_enabled: landing, demo_enabled: demo || demoOnly, signup_enabled: !signupDisabled, ...(historyImport ? { history_import: true } : {}), ...(tripShare ? { trip_share: true } : {}), ...(designPreview === null ? {} : { design_preview: designPreview }), ...(demoOnly ? { demo_only: true, events_enabled: true, app_url: "https://rivolt.dev" } : {}) },
        tiles: { url: noTiles ? "" : tilesUrl || "/api/maps/tiles/us.pmtiles", chargers_url: tilesUrl ? tilesUrl.replace("us.pmtiles", "chargers.pmtiles") : "/api/maps/tiles/chargers.pmtiles", glyphs_url: "/api/maps/glyphs/{fontstack}/{range}.pbf", dem_url: "/api/maps/dem/{z}/{x}/{y}.png", dem_minzoom: 3, dem_maxzoom: 10 },
        valhalla: { path: "/api/maps/valhalla" },
        impersonation: { disabled: true },
      });
    }
    if (p === "/api/demo") {
      return demo || demoOnly
        ? json(route, { enabled: true, vehicle_id: VEHICLE_ID, home_label: "Sample lot" })
        : json(route, { error: "not found" }, 404);
    }
    if (p === "/api/settings/statement-email") {
      return json(route, { enabled: false, available: true, last_sent_period: null });
    }
    if (p === "/api/statement-email/preview") {
      return json(route, {
        subject: "Your Rivian cost for September: $88.00",
        text: "Hi there,\n\nHere's your September statement from Rivolt.\n\nYou spent $88.00 on charging",
        html: "<p>Here's your September statement.</p>",
        will_send: false,
        reason: "not_opted_in",
      });
    }
    if (p === "/api/ledger/monthly") return json(route, ledgerMonthFixture(url.searchParams.get("month") || month, new Date(e2eNow())));
    // Off-peak savings: in the demo, the demo owner's last complete month against the example schedule.
    if (p === "/api/ledger/savings")
      return json(route, { version: 1, tz: "America/Los_Angeles", currency: "USD", schedule_tz: "America/Los_Angeles", base_rate: 0.16, could_have_saved: 9.6, sessions_considered: 12, sessions_moved: 10, sessions_left_out: 2, left_out_reasons: { plugged_in_too_briefly: 2 }, as_charged_total: 38.4, if_moved_total: 28.8, basis: "Each home charge is priced again at the cheapest of your off-peak windows that its plug-in time could have held in full, from your own sessions only. It is an estimate: your real bill can differ, and charges that could not move are left out." });
    if (p === "/api/ledger/summary") return json(route, ledgerSummaryFixture(12, new Date(e2eNow())));
    if (p === "/api/health") {
      return rivian === "backend-down"
        ? json(route, { error: "down" }, 503)
        : json(route, { ok: true, version: "test", time: iso(0) });
    }
    if (p === "/api/settings/rivian/") {
      return json(route, {
        enabled: true,
        authenticated: rivian === "ok" || rivian === "reauth" || rivian === "mfa" || rivian === "paused",
        mfa_pending: rivian === "mfa",
        needs_reauth: rivian === "reauth",
        paused: rivian === "paused",
        paused_reason: rivian === "paused" ? "operator_pause" : undefined,
      });
    }
    if (p === "/api/vehicles") {
      return json(route, [{ id: VEHICLE_ID, vin: "SAMPLE0000000001", name: "Sample R1S", model: "R1S", pack_kwh: 135 }]);
    }
    if ((chargeCase || parkedCase || driveCase) && p === "/api/settings/ambient-temp") return json(route, { enabled: true });
    if (p === `/api/vehicles/${VEHICLE_ID}/now`) {
      if (!nowEndpoint) return json(route, { error: "not stubbed" }, 404);
      const st = scenario === "charging" ? "charging" : scenario === "driving" ? "driving" : scenario === "asleep" ? "asleep" : "parked";
      return json(route, {
        version: 1, at: iso(8_000), location_fix_at: iso(3 * 3_600_000), connection: accessRefused ? "live" : "replay", ...(accessRefused ? { access: "refused" } : {}), state: st,
        state_since: parkedFix ? (scenario === "parked" && parkedFix.wakes.length ? parkedFix.wakes[parkedFix.wakes.length - 1].t : parkedFix.parked_since) : iso(2 * 3_600_000), soc_at_state_start: 68, tire_pressure_min_bar: 2.8, failed_sleeps_6h: failedSleeps6h,
        charge: scenario === "charging" ? { started_at: iso(chargeCase ? chargeCase.elapsedMin * 60_000 : 3_600_000), soc_start: chargeCase ? Math.round(chargeCase.soc(0)) : 40, peak_kw: 11, ...(chargeCase ? { cost: Math.round((chargeCase.soc(chargeCase.elapsedMin) - chargeCase.soc(0)) * 1.35 * (chargeCase.kw(0) >= 50 ? 0.48 : 0.15) * 100) / 100, currency: "USD", cost_is_estimate: true, cost_source: "home_rate" } : {}) } : null,
        ...((chargeCase && scenario === "charging") || (driveCase && scenario === "driving") || parkedFix ? { ambient: { temp_c: 12, condition: "clear", wind_kph: 16 } } : {}),
      });
    }
    // This week's short sleeps against the truck's own last 30 days: 9 against a usual 5.
    if (p === `/api/vehicles/${VEHICLE_ID}/sleep-health`) {
      return json(route, { version: 1, state: "more", this_week: { days: 7, sleeps: 30, failed_sleeps: 9 }, baseline_days: 30, usual_failed_sleeps: 5, more_by: 4 });
    }
    if (p === `/api/vehicles/${VEHICLE_ID}/parked-series`) {
      if (parkedDelayMs > 0) await new Promise((r) => setTimeout(r, parkedDelayMs));
      if (!parkedCase || parkedCase === "gone") return json(route, { error: "not stubbed" }, 404);
      return json(route, parkedFix);
    }
    if (p === `/api/vehicles/${VEHICLE_ID}/drain`) {
      if (drain === "absent") return json(route, { error: "not stubbed" }, 404);
      const ok = drain === "ok";
      const w = (days: number, rate: number) => ({
        drain_pct_per_day: ok ? rate : null, drain_kwh_per_day: ok ? +(rate * 1.35).toFixed(1) : null,
        idle_awake_hours_per_day: ok ? 0.9 : null, sleeps: ok ? days * 3 : 1, quick_rewakes: ok ? Math.round(days / 2) : 0,
        median_sleep_seconds: ok ? 16_000 : null, parked_hours: ok ? days * 20 : 9,
        power_state_observed_hours: ok ? days * 22 : 9, days_in_window: days, days_with_data: ok ? days - 1 : 1,
        days_excluded: { insufficient: ok ? 1 : days - 1 }, sufficient: ok,
        ...(ok ? { split: { sufficient: true, asleep_hours: days * 18, awake_hours: days * 2, asleep_points_lost: 1, awake_points_lost: Math.round(days / 7) * 4, awake_share_of_loss: (Math.round(days / 7) * 4) / (1 + Math.round(days / 7) * 4), awake_share_of_time: 0.1, min_hours: 48, min_points_lost: 3 } } : {}),
      });
      const daily = Array.from({ length: 30 }, (_, i) => {
        const excluded = !ok ? (i < 28 ? "insufficient" : null) : i % 9 === 4 ? "insufficient" : null;
        return {
          day: new Date(e2eNow() - (29 - i) * 86_400_000).toISOString().slice(0, 10),
          drain_pct: excluded || !ok ? null : 0.6 + ((i * 7) % 10) / 10,
          idle_awake_hours: ok ? 0.9 : null, parked_hours: ok ? 20 : 0.3, sleeps: 3, quick_rewakes: 0, excluded,
        };
      });
      return json(route, { version: 1, generated_at: iso(0), tz: "UTC", pack_kwh: 135, windows: { "7d": w(7, 0.9), "30d": w(30, 1.1) }, daily });
    }
    // Where a plan from the truck starts (the planner's From row): the state frame's position, as a recent fix; none without a fix.
    if (p === `/api/trips/start/${VEHICLE_ID}`) {
      const st = vehicleState(scenario);
      if (noFix) return json(route, { position: null });
      const away = parkedPlace === "away" ? { lat: 40.05, lon: -100.0 } : { lat: st.latitude, lon: st.longitude };
      return json(route, { position: { ...away, soc: st.battery_level_pct, at: st.at } });
    }
    if (p === `/api/state/${VEHICLE_ID}`) {
      const st = vehicleState(scenario);
      // The Now card's ring says the battery the graph ends at.
      if (parkedFix?.points.length) st.battery_level_pct = parkedFix.points[parkedFix.points.length - 1].soc;
      // A truck that is asleep sends no frames: its last one is when the open sleep began, which is the time the chip says.
      const openSleep = scenario === "asleep" ? parkedFix?.sleeps.find((x) => x.open) : null;
      if (openSleep) st.at = openSleep.from;
      if (noFix) Object.assign(st, { latitude: 0, longitude: 0 });
      if (parkedPlace === "away") Object.assign(st, { latitude: 40.05, longitude: -100.0 });
      if (driveCase && scenario === "driving") {
        const m = driveCase.elapsedMin;
        Object.assign(st, { speed_kph: driveCase.mph(m) * 1.609344, battery_level_pct: driveCase.soc(m) });
      }
      if (chargeCase && scenario === "charging") {
        const m = chargeCase.elapsedMin;
        Object.assign(st, { battery_level_pct: chargeCase.soc(m), charger_power_kw: chargeCase.kw(m), charge_target_pct: chargeCase.targetPct ?? 80 });
      }
      return json(route, st);
    }
    if (p === `/api/live-session/${VEHICLE_ID}`) {
      // The open charge in progress, at the state's own figures (52 % and 11 kW). Only with liveSamples: the other specs keep today's 404.
      if (!liveSamples || scenario !== "charging") return json(route, { error: "not stubbed" }, 404);
      return json(route, {
        at: iso(5_000), vehicle_id: VEHICLE_ID, active: true, vehicle_charger_state: "charging_active", start_time: iso(3_600_000),
        time_elapsed_seconds: 3600, time_remaining_seconds: 5400, power_kw: 11, kilometers_charged_per_hour: 60, range_added_km: 60,
        total_charged_energy_kwh: 11, soc_pct: 52, current_price: "0", current_currency: "USD", is_free_session: false, is_rivian_charger: false,
      });
    }
    if (p === `/api/live-destination/${VEHICLE_ID}`) {
      if (!liveDestination) return json(route, { error: "not found" }, 404);
      if (liveDestination === "none") return route.fulfill({ status: 204 });
      return json(route, { name: "Test Depot", lat: 40.3, lon: -100.45, eta: iso(-1_500_000), miles_left: 12.4, route: "_srtkA~lyh~D_cmA~hbE_etB~s`B", route_precision: 6 });
    }
    if (p === `/api/live-drive/${VEHICLE_ID}`) {
      if (scenario !== "driving") return route.fulfill({ status: 204 });
      return json(route, {
        vehicle_id: VEHICLE_ID, number: 1, started_at: iso(driveCase ? driveCase.elapsedMin * 60_000 : 600_000), ended_at: iso(0), elapsed_sec: driveCase ? driveCase.elapsedMin * 60 : 600,
        start_soc_pct: 60, end_soc_pct: 58, soc_used_pct: 2, start_odometer_mi: 12_417, end_odometer_mi: 12_427,
        distance_mi: 10, max_speed_mph: 62, avg_speed_mph: 40, energy_used_kwh: 2.7, mi_per_kwh: 3.7, pack_kwh: 135,
      });
    }
    if (p === "/api/settings/planner") {
      return route.request().method() === "PUT"
        ? json(route, JSON.parse(route.request().postData() ?? "{}"))
        : json(route, { drive_mode: "EVERYDAY", corridor: "normal", start_exclude_mi: 0, min_fast_kw: 0, layers_on: ["dcfc"], preferred_only: false, weather_on: true, radar_on: true });
    }
    if (p === "/api/settings/home-location") return json(route, parkedPlace === "unknown" ? { set: false, latitude: 0, longitude: 0, label: "" } : { set: true, ...HOME, label: "Home" });
    if (p === "/api/settings/charging/") {
      return json(route, { home_price_per_kwh: 0.11, home_currency: "USD", gas_price_per_gallon: 4, comparison_mpg: 20 });
    }
    if (p === "/api/settings/charging/networks") return json(route, []);
    if (p === "/api/sleep-activity") {
      const days = Array.from({ length: 14 }, (_, i) => ({
        day: new Date(e2eNow() - (13 - i) * 86_400_000).toISOString().slice(0, 10) + "T00:00:00Z",
        asleep_h: 20, idle_awake_h: 0.5 + (i % 4) * 0.3, sleeps: 3, failed_sleeps: i === 13 ? 4 : 0,
      }));
      return json(route, days);
    }
    if (p === "/api/drives") return json(route, [
        drive(1, 0.1, 12),
        // Two adjacent short errands that fold into one row; the second
        // doesn't return to its origin, so round-trip merging stays out.
        drive(2, 0.0007, 1.1, { StartedAt: iso(3_600_000), EndedAt: iso(3_300_000) }),
        drive(3, 0.0004, 0.9, {
          StartedAt: iso(2_700_000), EndedAt: iso(2_400_000),
          StartLat: 40.3, StartLon: -100.2, EndLat: 40.5, EndLon: -100.4,
        }),
        drive(4, 1, 34),
      ]);
    // The drive list's route thumbnails: a made-up short polyline for each id asked (near (10, 10), nowhere real), 24 points.
    if (p === "/api/drives/route-thumbs") {
      const ids = (url.searchParams.get("ids") ?? "").split(",").filter(Boolean);
      const poly = encodeThumb(Array.from({ length: 24 }, (_, i) => [10 + i * 0.002, 10 + 0.01 * Math.sin(i / 3)] as [number, number]));
      // drive-4 has no stored route (a gap, an import): the server leaves it out, and its row shows the quiet empty slot.
      return json(route, Object.fromEntries(ids.filter((id) => id !== "drive-4").map((id) => [id, poly])));
    }
    if (p === "/api/charges") {
      return json(route, [
        ...(chargeCase && scenario === "charging" ? [charge(9, 0, { StartedAt: iso(chargeCase.elapsedMin * 60_000), EndedAt: iso(0), FinalState: "charging_active", StartSoCPct: Math.round(chargeCase.soc(0)), EndSoCPct: Math.round(chargeCase.soc(chargeCase.elapsedMin)), MaxPowerKW: 11 })] : []),
        ...(!chargeCase && liveSamples && scenario === "charging" ? [charge(9, 0, { StartedAt: iso(3_600_000), EndedAt: iso(0), FinalState: "charging_active", StartSoCPct: 40, EndSoCPct: 52, MaxPowerKW: 11 })] : []),
        charge(1, 0.5),
        charge(2, 2, { MaxPowerKW: 150, Cost: 18.2, CostSource: "network_estimate", PricePerKWh: 0.4, Lat: 40.9, Lon: -100.9 }),
        charge(3, 4, { Cost: 0, CostSource: "", PricePerKWh: 0, Lat: 41.2, Lon: -100.5 }),
      ]);
    }
    if (p === "/api/charges/clusters") return json(route, []);
    if (p === "/api/samples") {
      // A believable window of samples (every 30 s) so the drive and
      // charge charts render with real axes.
      const since = Date.parse(url.searchParams.get("since") || "") || e2eNow() - 3_600_000;
      const until = Date.parse(url.searchParams.get("until") || "") || since + 3_600_000;
      const out: Record<string, unknown>[] = [];
      if (chargeCase && scenario === "charging") {
        const now = e2eNow();
        const start = now - chargeCase.elapsedMin * 60_000;
        for (let t = Math.max(since, start), i = 0; t <= Math.min(until, now) && i < 2000; t += 30_000, i++) {
          const m = (t - start) / 60_000;
          out.push({ VehicleID: VEHICLE_ID, At: new Date(t).toISOString(), BatteryLevelPct: chargeCase.soc(m), RangeMi: 200, OdometerMi: 1000, ChargeLimitPct: chargeCase.targetPct ?? 80, InsideTempC: 20, OutsideTempC: 12, Source: "live", Lat: 40, Lon: -100, SpeedMph: 0, ShiftState: "P", ChargingState: "charging_active", ChargerPowerKW: chargeCase.kw(m), ...((chargeCase.pack ? chargeCase.pack(m) : 30) != null ? { pack_temp_avg_c: chargeCase.pack ? chargeCase.pack(m) : 30 } : {}) });
        }
        return json(route, out);
      }
      if (driveCase && scenario === "driving") {
        const now = e2eNow();
        const start = now - driveCase.elapsedMin * 60_000;
        for (let t = Math.max(since, start), i = 0; t <= Math.min(until, now) && i < 2000; t += 10_000, i++) {
          const m = (t - start) / 60_000;
          out.push({ VehicleID: VEHICLE_ID, At: new Date(t).toISOString(), BatteryLevelPct: driveCase.soc(m), RangeMi: 200, OdometerMi: 1000 + m, ChargeLimitPct: 80, InsideTempC: 20, OutsideTempC: 12, Source: "live", Lat: 40.2 + m * 0.002, Lon: -100.3 + m * 0.002, SpeedMph: driveCase.mph(m), ShiftState: "D", ChargingState: "", ChargerPowerKW: 0 });
        }
        return json(route, out);
      }
      if (liveSamples) {
        const now = e2eNow();
        for (let t = since, i = 0; t <= Math.min(until, now) && i < 400; t += 30_000, i++) {
          const base = { VehicleID: VEHICLE_ID, At: new Date(t).toISOString(), RangeMi: 200, OdometerMi: 1000, ChargeLimitPct: 80, InsideTempC: 20, OutsideTempC: 12, Source: "live" };
          out.push(scenario === "driving"
            ? { ...base, BatteryLevelPct: 60 - i * 0.05, Lat: 40.2 + ((t - now) / 600_000) * 0.02, Lon: -100.3 + ((t - now) / 600_000) * 0.025 + 0.002 * Math.sin(i / 3), SpeedMph: 45, ShiftState: "D", ChargingState: "", ChargerPowerKW: 0 }
            : { ...base, BatteryLevelPct: 52 - ((now - t) / 30_000) * 0.1, Lat: 40, Lon: -100, SpeedMph: 0, ShiftState: "P", ChargingState: "charging_active", ChargerPowerKW: 11 - 4 * Math.min(1, (now - t) / 3_600_000), pack_temp_avg_c: 30 - ((now - t) / 3_600_000) * 6, pack_temp_min_c: 28 - ((now - t) / 3_600_000) * 6, pack_temp_max_c: 32 - ((now - t) / 3_600_000) * 6 });
        }
        return json(route, out);
      }
      for (let t = since, i = 0; t <= until && i < 400; t += 30_000, i++) {
        const k = i / 60;
        out.push({
          VehicleID: VEHICLE_ID, At: new Date(t).toISOString(), BatteryLevelPct: 70 - i * 0.08,
          RangeMi: 220 - i * 0.2, OdometerMi: 1000 + i * 0.4, Lat: 40 + k * 0.01, Lon: -100 + k * 0.01,
          SpeedMph: i > 5 && i < 50 ? 45 + 15 * Math.sin(i / 4) : 0, ShiftState: i > 5 && i < 50 ? "D" : "P",
          ChargingState: i >= 50 ? "charging_active" : "", ChargerPowerKW: i >= 50 ? 11 : 0, ChargeLimitPct: 80,
          InsideTempC: 20, OutsideTempC: 12, DriveNumber: 1, ChargeNumber: 1, Source: "live",
          altitude_m: 200 + 30 * Math.sin(i / 9), pack_temp_avg_c: 25 + i * 0.02,
        });
      }
      return json(route, out);
    }
    if (p === "/api/demo/trips") {
      return demo || demoOnly ? json(route, { trips: DEMO_PRESETS }) : json(route, { error: "not found" }, 404);
    }
    const dp = p.match(/^\/api\/demo\/trips\/([a-z0-9-]+)\/plan$/);
    if (dp) {
      return demo && DEMO_PRESETS.some((x) => x.id === dp[1]) ? json(route, DEMO_PLAN) : json(route, { error: "not found" }, 404);
    }
    if (p === "/api/trips/saved") {
      const inputs = {
        origin: { lat: 40.0, lon: -100.0, label: "Home" },
        destination: { lat: 41.0, lon: -101.0, label: "Sample destination" },
        extra_stops: [],
      };
      return json(
        route,
        ["none", "suggested", "progress", "full", "partial"].map((k, i) => ({
          id: `st-${k}`, name: `Sample trip ${i + 1}`, inputs, created_at: iso(86_400_000), updated_at: iso(86_400_000),
        })),
      );
    }
    const pva = p.match(/^\/api\/trips\/saved\/st-(none|suggested|progress|full|partial)\/actual$/);
    if (pva) {
      const k = pva[1];
      const base = { version: 1, saved_trip_id: `st-${k}` };
      if (k === "none") return json(route, { ...base, status: "none", link: null, candidates: [], comparison: null });
      if (k === "progress") {
        const cand0 = { trip_id: "trip_9", started_at: iso(2 * 3_600_000), ended_at: iso(0), confidence: 0.9, band: "high", signals: {}, in_progress: true };
        return json(route, { ...base, status: "suggested", link: null, candidates: [cand0], comparison: null });
      }
      const metric = (metric: string, unit: string, planned: number, actual: number | null, extra: object = {}) => ({
        metric, unit, planned, actual, delta: actual == null ? null : actual - planned, reasons: [], ...extra,
      });
      const comparison = {
        currency: "USD", plan_from: k === "suggested" ? "current" : "snapshot",
        leg: { started_at: iso(3 * 86_400_000), arrived_at: iso(3 * 86_400_000 - 40_000_000), miles: 612 },
        metrics: [
          k === "partial"
            ? metric("cost", "USD", 52.1, null, { actual_complete: false, actual_known: 21.12, unpriced_sessions: 2 })
            : metric("cost", "USD", 52.1, 48.22, {
                actual_complete: true, actual_known: 48.22, unpriced_sessions: 0,
                actual_sources: { rivian: 30.1, network_estimate: 18.12 },
                reasons: [
                  { code: "rate_differed", amount: -3.88, detail: "Sample network billed $0.48/kWh vs $0.56 planned" },
                  { code: "extra_stop", amount: 2.1, detail: "You made an extra fast-charge stop." },
                ],
              }),
          metric("energy_kwh", "kWh", 150, 146),
          metric("dcfc_stops", "count", 3, 4, { reasons: [{ code: "extra_stop", amount: 9.5, detail: "One extra stop after a detour" }] }),
          metric("arrival_soc", "pct", 22, 18),
          metric("duration", "min", 640, 700, { reasons: [{ code: "extra_stop", amount: null, detail: "The extra stop added about an hour" }] }),
        ],
        stops: [
          { match: "same_station", planned: { name: "Sample stop A" }, actual: { network: "Sample network" } },
          { match: "extra", planned: null, actual: { network: "Sample network" } },
        ],
      };
      const cand = { trip_id: "trip_1", started_at: iso(3 * 86_400_000), ended_at: iso(3 * 86_400_000 - 40_000_000), confidence: 0.91, band: "high", signals: {} };
      if (k === "suggested") return json(route, { ...base, status: "suggested", link: null, candidates: [cand], comparison });
      return json(route, {
        ...base, status: "linked", candidates: [cand], comparison,
        link: { trip_id: "trip_1", confidence: 0.91, band: "high", linked_at: iso(86_400_000) },
      });
    }
    if (demo && p === `/api/vehicles/${VEHICLE_ID}/cold-range`) {
      const t = Number(new URL(route.request().url()).searchParams.get("temp_c") ?? 4.4);
      return json(route, {
        units: "imperial", distance_unit: "mi", efficiency_unit: "mi/kWh", temp_c: t, efficiency_low: 2.3, efficiency_high: 2.7, range_low: 270, range_high: 310,
        based_on: { drives: 9, miles: 240, temp_lo_c: t - 4, temp_hi_c: t + 4 }, available: [4.4, 15.6, 26.7], min_drives: 5, min_miles: 50,
      });
    }
    if (p === `/api/vehicles/${VEHICLE_ID}/trends`) {
      // The demo's generated history is short: one qualifying month, so the card shows its sparse sentences.
      return json(route, {
        units: "imperial", distance_unit: "mi", efficiency_unit: "mi/kWh", timezone: "UTC", months: 12, min_month_distance: 50, min_months: 3, qualifying_months: 1,
        efficiency: [{ month: "2026-10", distance: 48, energy_kwh: 19, efficiency: 2.5, drives: 4 }],
        capacity: { samples: [], median_kwh: null, spec_kwh: 131, reported_kwh: 129, qualifying_count: 0, span_days: 0, min_samples: 5, min_span_days: 30 },
      });
    }
    if (p === `/api/vehicles/${VEHICLE_ID}/pack-health`) {
      const samples = Array.from({ length: 8 }, (_, i) => ({
        vehicle_id: VEHICLE_ID, charge_id: `c${i}`, at: iso((8 - i) * 5 * 86_400_000),
        pack_kwh_effective: 130 - i * 0.2, soc_delta_pct: 50, energy_delivered_kwh: 65, derate_active: false,
      }));
      return json(route, {
        samples,
        headline: {
          effective_kwh: 128.6, nameplate_kwh: 135, pct_of_nameplate: 95, window: 5, sample_count: 8,
          reported_kwh: 129, documented_kwh: 135, reported_pct_of_documented: 95.5,
        },
      });
    }
    if (p === "/api/admin/idp-delete-failures") {
      return json(route, [
        { id: "f1", username: "former-user@example.com", error: "identity provider returned 503", attempts: 2,
          failed_at: iso(86_400_000), last_tried: iso(3_600_000), account_exists: false },
        { id: "f2", username: "returned-user@example.com", error: "identity provider returned 503", attempts: 1,
          failed_at: iso(86_400_000), last_tried: iso(7_200_000), account_exists: true, account_user_id: "33333333-3333-3333-3333-333333333333" },
      ]);
    }
    if (p === "/api/admin/users") return json(route, { users: [] });
    // The charger corridor query: signed in it finds none along the stub's routes
    // (the chips and their "no chargers here" note show); the demo never calls it.
    if (p === "/api/maps/chargers-along") return json(route, { chargers: [], count: 0 });
    if (p === "/api/maps/corridor-layers") return json(route, { pois: [], count: 0, total: 0, asof: "", route_km: 0 });
    // Anything else answers 404 like an absent feature.
    return json(route, { error: "not stubbed" }, 404);
  });
}

// encodeThumb is a precision-5 polyline of (lat, lon) points, for the stub's thumbnails.
function encodeThumb(pts: [number, number][]): string {
  let out = "";
  let pLa = 0;
  let pLo = 0;
  const put = (v: number) => {
    let u = v < 0 ? ~(v << 1) : v << 1;
    while (u >= 0x20) {
      out += String.fromCharCode((0x20 | (u & 0x1f)) + 63);
      u >>= 5;
    }
    out += String.fromCharCode(u + 63);
  };
  for (const [la, lo] of pts) {
    const a = Math.round(la * 1e5);
    const b = Math.round(lo * 1e5);
    put(a - pLa);
    put(b - pLo);
    pLa = a;
    pLo = b;
  }
  return out;
}

// allTime shows every row the stub has, whatever day of the month it is. The default period is this month (the browser's own, UTC on the CI
// runners), and the stub's rows are a few hours to days old: in the first hours of a month the only rows inside it are the newest few, which the
// feed folds ("2 short drives"), so a spec that opens a row finds no link. A spec about the period itself sets its own.
export async function allTime(page: Page): Promise<void> {
  await page.addInitScript(() => localStorage.setItem("rivolt.period", JSON.stringify({ kind: "all", offset: 0 })));
}

// GET /api/admin/users as the server answers it, over a fixed list: ?ids= picks rows, otherwise ?q and
// ?f filter (the list's own rules, src/lib/adminUsers), ?limit pages with an opaque cursor, and the first
// page carries the counts. The rows keep the order given.
const CHIP_IDS: UserFilter[] = ["all", "attention", "reauth", "nodata", "admins", "disabled", "live"];
export function adminUsersReply(users: AdminUserRow[], url: URL, now = e2eNow()) {
  const ids = url.searchParams.get("ids");
  if (ids) {
    const want = ids.split(",");
    return { users: users.filter((u) => want.includes(u.id)) };
  }
  const f = (url.searchParams.get("f") ?? "all") as UserFilter;
  const all = filterUsers(users, url.searchParams.get("q") ?? "", CHIP_IDS.includes(f) ? f : "all", now);
  const limit = Number(url.searchParams.get("limit") || 50);
  const from = Number(url.searchParams.get("cursor") || 0);
  const page = all.slice(from, from + limit);
  const out: Record<string, unknown> = { users: page };
  if (from + limit < all.length) out.next_cursor = String(from + limit);
  if (!url.searchParams.get("cursor")) {
    const counts: Record<string, number> = Object.fromEntries(CHIP_IDS.map((c) => [c, filterUsers(users, "", c, now).length]));
    counts.active_admins = users.filter((u) => u.role === "admin" && !u.disabled).length;
    out.counts = counts;
  }
  return out;
}

// Serves GET /api/admin/users from a fixed list (adminUsersReply); other methods fall through.
export async function stubAdminUsers(page: Page, users: unknown[]) {
  await page.route(
    (u) => u.pathname === "/api/admin/users",
    (r) => (r.request().method() === "GET" ? r.fulfill({ json: adminUsersReply(users as AdminUserRow[], new URL(r.request().url())) }) : r.fallback()),
  );
}
