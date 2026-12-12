import { ApiError, isReconnecting, type FromPosition, type SavedTripInputs, type TripPlanMultidayDay, type TripPlanMultidayResponse } from "../lib/api";
import { formatAgo } from "../lib/nowState";
import { routePrefsWire, type RoutePrefs } from "./routePrefs";

// Selection is what the form actually plans against. lat/lon are
// resolved (search result, preset, or current vehicle position);
// label is human-readable so the form can render "From: Home" and
// not bother the user with raw coordinates.
export type Selection = {
  lat: number;
  lon: number;
  label: string;
  place?: string;
} | null;

// LAST_TRIP_KEY versions the localStorage shape. Bump on breaking
// changes to the persisted struct so a stale entry from an older
// build can't crash the page on rehydrate.
export const LAST_TRIP_KEY = "rivolt:trip-planner:last-trip:v1";

// HOME_LABEL_RADIUS_M is how close a selected point must be to the
// saved home location before the planner relabels it. 150 m covers
// driveway-vs-street-address geocode jitter without false-positiving
// onto a neighbor's lot.
export const HOME_LABEL_RADIUS_M = 150;

export function haversineMeters(
  a: { lat: number; lon: number },
  b: { lat: number; lon: number },
): number {
  const R = 6371000;
  const toRad = (x: number) => (x * Math.PI) / 180;
  const dLat = toRad(b.lat - a.lat);
  const dLon = toRad(b.lon - a.lon);
  const sLat = Math.sin(dLat / 2);
  const sLon = Math.sin(dLon / 2);
  const h =
    sLat * sLat +
    Math.cos(toRad(a.lat)) * Math.cos(toRad(b.lat)) * sLon * sLon;
  return 2 * R * Math.asin(Math.sqrt(h));
}

export type HomePoint = { latitude: number; longitude: number; label?: string };

export function relabelIfHome<T extends { lat: number; lon: number; label: string }>(
  sel: T,
  home: HomePoint | null,
): T {
  if (!home) return sel;
  const d = haversineMeters(
    { lat: sel.lat, lon: sel.lon },
    { lat: home.latitude, lon: home.longitude },
  );
  if (d > HOME_LABEL_RADIUS_M) return sel;
  return { ...sel, label: home.label || "Home" };
}

// truckStartLabel is the From row for a plan from the truck: where it is, or, when the server marked the fix last_known (old, and the
// truck has not driven since), where it was parked and when it was last seen there.
export function truckStartLabel(p: Pick<FromPosition, "at" | "last_known">, nowMs: number = Date.now()): string {
  if (!p.last_known) return "Current vehicle position";
  const at = Date.parse(p.at);
  return `Parked truck, last seen ${formatAgo(Number.isFinite(at) ? (nowMs - at) / 1000 : NaN)}`;
}

// storedPlace is a place as it is kept (a saved trip, the remembered last trip): a last-known truck start keeps "Parked truck" without
// its age, which would read wrong when the trip is opened later.
export function storedPlace<T extends { label: string }>(sel: T): T {
  return /^Parked truck, last seen /.test(sel.label) ? { ...sel, label: "Parked truck" } : sel;
}

// replanFromWords says where a re-plan from the truck started: "from your truck at 61%, as of 5:40 PM", or, for a last-known spot (an old
// fix the truck has not driven away from), "from where your truck was parked at 61%, last seen 3 d ago" (a time of day alone would hide days).
export function replanFromWords(p: Pick<FromPosition, "soc" | "at" | "last_known">, nowMs: number = Date.now()): string {
  const soc = Math.round(p.soc);
  if (p.last_known) {
    const at = Date.parse(p.at);
    return `from where your truck was parked at ${soc}%, last seen ${formatAgo(Number.isFinite(at) ? (nowMs - at) / 1000 : NaN)}`;
  }
  return `from your truck at ${soc}%, as of ${new Date(p.at).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" })}`;
}

export type LastTrip = {
  origin: NonNullable<Selection>;
  destination: NonNullable<Selection>;
  extraStops: NonNullable<Selection>[];
  targetSoc: string;
  driveMode: DriveMode;
  hasAdapter: boolean;
  routePrefs?: RoutePrefs;
};

export function readLastTrip(): LastTrip | null {
  try {
    const raw = localStorage.getItem(LAST_TRIP_KEY);
    if (!raw) {
      console.debug("[trip-planner] no saved trip in localStorage");
      return null;
    }
    const parsed = JSON.parse(raw) as LastTrip;
    console.debug("[trip-planner] hydrated last trip:", parsed);
    return parsed;
  } catch (e) {
    console.warn("[trip-planner] readLastTrip failed:", e);
    return null;
  }
}

export function writeLastTrip(t: LastTrip): void {
  try {
    localStorage.setItem(LAST_TRIP_KEY, JSON.stringify({ ...t, origin: storedPlace(t.origin) }));
    console.debug("[trip-planner] saved last trip:", t);
  } catch (e) {
    console.warn("[trip-planner] writeLastTrip failed:", e);
  }
}

// collectInputs folds the current form state into the SavedTripInputs
// shape the backend persists. Centralized so save + future "what
// changed since the snapshot?" comparisons stay in sync.
export function collectInputs(s: {
  origin: NonNullable<Selection>;
  destination: NonNullable<Selection>;
  extraStops: NonNullable<Selection>[];
  overnightFlags: boolean[];
  maxOvernightSoCPct: number;
  overnightL2Kw: number;
  overnightDepartureLocal: string;
  overnightSettings: NonNullable<SavedTripInputs["overnight_settings"]>;
  targetSoc: string;
  startingSoc: string;
  driveMode: DriveMode;
  hasAdapter: boolean;
  departureAt: string;
  routePrefs?: RoutePrefs;
}): SavedTripInputs {
  const hasOvernight = s.overnightFlags.some(Boolean);
  return {
    origin: storedPlace(s.origin),
    destination: s.destination,
    extra_stops: s.extraStops,
    target_soc: s.targetSoc,
    starting_soc: s.startingSoc,
    drive_mode: s.driveMode,
    has_adapter: s.hasAdapter,
    departure_at: s.departureAt,
    ...(s.routePrefs && routePrefsWire(s.routePrefs) ? { route_preferences: routePrefsWire(s.routePrefs) } : {}),
    // Only persist multi-day fields when actually used — single-day
    // saves stay byte-compatible with the pre-multi-day schema.
    ...(hasOvernight
      ? {
          overnight_flags: s.overnightFlags,
          max_overnight_soc_pct: s.maxOvernightSoCPct,
          overnight_l2_kw: s.overnightL2Kw,
          overnight_departure_local: s.overnightDepartureLocal,
          overnight_settings: s.overnightSettings,
        }
      : {}),
  };
}

// DriveMode is restricted to the two values the dropdown surfaces.
// Older saved-trip / planner-prefs payloads may still carry empty
// or now-retired values (SPORT/WINTER/OFF_ROAD_AUTO); the
// normalizeDriveMode helper below coerces them to EVERYDAY so the
// controlled select always matches an option and Rivian gets a
// valid enum.
export type DriveMode = "EVERYDAY" | "DISTANCE";

export function normalizeDriveMode(v: unknown): DriveMode {
  return v === "DISTANCE" ? "DISTANCE" : "EVERYDAY";
}

// retryOnceAfterReconnect runs a plan once more after the server's Retry-After (at most 10 s) when it said
// it is reconnecting. Only once: every plan spends the shared planner quota.
export async function retryOnceAfterReconnect<T>(
  run: () => Promise<T>,
  wait: (ms: number) => Promise<void> = (ms) => new Promise((r) => setTimeout(r, ms)),
): Promise<T> {
  try {
    return await run();
  } catch (err) {
    if (!isReconnecting(err)) throw err;
    await wait(Math.min((err as ApiError).retryAfter ?? 0, 10) * 1000);
    return run();
  }
}

// planErrorCopy turns a failed plan request into one sentence of cause and one
// of what to do, in plain words.
export function planErrorCopy(err: unknown): { title: string; detail: string } {
  // The server that holds this account's Rivian connection did not answer (a 503 that says when to retry): a few seconds, not an outage.
  if (isReconnecting(err)) {
    return { title: "Reconnecting to Rivian.", detail: "Nothing is wrong with your trip. Try again in a moment." };
  }
  if (err instanceof ApiError) {
    // The truck has not reported lately: the server's own sentence says what to do.
    if (err.status === 409 && (err.body as { class?: string } | null)?.class === "no_position") {
      return { title: err.message, detail: "" };
    }
    if (err.status === 429) {
      const sec = (err.body as { retry_after_sec?: number } | null)?.retry_after_sec;
      const min = typeof sec === "number" && sec > 0 ? Math.max(1, Math.ceil(sec / 60)) : null;
      return {
        title: "You've planned a lot in the last hour.",
        detail: `Planning is limited to protect the shared Rivian connection. Try again in ${min ? `about ${min} minute${min === 1 ? "" : "s"}` : "a little while"}.`,
      };
    }
    // No truck linked to the account: the server cannot plan with Rivian, whatever starting charge was typed.
    if (err.status === 400 && /vehicle_id required|no vehicle linked/i.test(err.message)) {
      return {
        title: "Connect your Rivian to plan a trip.",
        detail: "Rivolt plans with Rivian's planner, which needs a connected truck. Connect it in Settings, then plan again.",
      };
    }
    if (err.status === 400 && /starting soc|vehicle|pack/i.test(err.message)) {
      return {
        title: "We don't know your truck's current charge.",
        detail: "Enter a starting charge above, or connect your Rivian so Rivolt can read it.",
      };
    }
    if (err.status === 400 && /10/.test(err.message)) {
      return /waypoint|point|stop|via/i.test(err.message)
        ? { title: err.message, detail: "Rivolt plans up to 10 points per day, including the start and end. Split the day or remove a via." }
        : { title: "Trips are limited to 10 days.", detail: "Split the trip into two." };
    }
    if (err.status === 400) return { title: err.message, detail: "Check the trip and try again." };
  } else if (err instanceof TypeError) {
    return { title: "We couldn't reach Rivolt.", detail: "Check your connection and try again." };
  }
  return {
    title: "Rivian's planner isn't answering right now.",
    detail: "Nothing is wrong with your trip. Try again in a few minutes.",
  };
}

// totalsOf sums a multi-day trip's days, for a saved trip that did not keep the planner's totals.
export function totalsOf(days: TripPlanMultidayDay[]): TripPlanMultidayResponse["total"] {
  const sum = { distance_meters: 0, drive_duration_sec: 0, charging_duration_sec: 0 };
  for (const d of days) {
    const r = d.plan.Routes?.[0];
    if (!r) continue;
    sum.distance_meters += r.TotalDriveDistanceMeters;
    sum.drive_duration_sec += r.TotalDriveDurationSec;
    sum.charging_duration_sec += r.TotalChargingDurationSec;
  }
  return sum;
}
