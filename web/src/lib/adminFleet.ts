import { api } from "./api";

// The admin site's fleet pages: Vehicles (GET /api/admin/vehicles), Live activity (/api/admin/fleet/activity) and
// Errors (/api/admin/fleet/errors). Kept out of api.ts so none of it ships in the driver bundle. The server sends no
// VIN, location or money for any of them.

export type VehicleFilter = "all" | "streaming" | "quiet" | "charging" | "driving";
export const VEHICLE_FILTERS: { id: VehicleFilter; label: string }[] = [
  { id: "all", label: "All" },
  { id: "streaming", label: "Streaming" },
  { id: "quiet", label: "No data" },
  { id: "driving", label: "Driving" },
  { id: "charging", label: "Charging" },
];
export function vehicleFilter(s: string | null): VehicleFilter {
  return VEHICLE_FILTERS.some((f) => f.id === s) ? (s as VehicleFilter) : "all";
}

export type AdminVehicleRow = {
  id: string;
  rivian_id: string;
  user_id: string;
  model?: string;
  model_year?: number;
  created_at: string;
  last_data_at?: string;
  pod?: string;
  streaming: boolean;
  open_charge: boolean; // charging now: the recorder's open charge row, written in the last 15 minutes
  driving: boolean; // driving now: likewise, the open drive row
  power_state?: string; // the newest frame's: sleep, standby, ready or go
  sleep_safe: boolean;
  quiet: boolean;
};
// quiet: streamed vehicles with no data for quiet_after_hours, the No data filter's count.
export type FleetNow = { streaming: number; driving: number; charging: number; quiet: number; quiet_after_hours: number };
export type AdminVehiclesPage = { vehicles: AdminVehicleRow[]; next?: string; now?: FleetNow };

export type ActivityKind = "signup" | "drive" | "charge" | "import";
export type ActivityItem = { at: string; key: string; kind: ActivityKind; user_id: string; detail?: Record<string, unknown> };
export type ActivityPage = { items: ActivityItem[]; next_before: string | null; window_hours: number };

export type FleetErrorKind = { kind: string; count: number; user_ids: string[]; reasons?: { reason: string; count: number }[] };
export type FleetErrors = { kinds: FleetErrorKind[]; sample: number; import_window_hours: number; no_data_after_hours: number; stuck_after_minutes?: number };

export const fleet = {
  vehicles: (f: VehicleFilter, after?: string) =>
    api.get<AdminVehiclesPage>(`/api/admin/vehicles?limit=50&filter=${f}${after ? `&after=${encodeURIComponent(after)}` : ""}`),
  activity: (before?: string) => api.get<ActivityPage>(`/api/admin/fleet/activity?limit=50${before ? `&before=${encodeURIComponent(before)}` : ""}`),
  errors: () => api.get<FleetErrors>("/api/admin/fleet/errors"),
};

export function vehicleName(v: Pick<AdminVehicleRow, "model" | "model_year" | "rivian_id">): string {
  return [v.model || "Vehicle", v.model_year ? String(v.model_year) : ""].filter(Boolean).join(" ");
}

const num = (v: unknown): number | null => (typeof v === "number" && Number.isFinite(v) ? v : null);
const str = (v: unknown): string => (typeof v === "string" ? v : "");
const count = (v: unknown, one: string, many: string) => {
  const n = num(v) ?? 0;
  return `${n} ${n === 1 ? one : many}`;
};
const mins = (v: unknown): string => {
  const m = num(v);
  if (m === null) return "in progress";
  return m < 60 ? `${m} min` : `${Math.floor(m / 60)} h ${m % 60} min`;
};

// activityText is one Live entry as a line (who is shown next to it).
export function activityText(it: ActivityItem): string {
  const d = it.detail ?? {};
  switch (it.kind) {
    case "signup":
      return "Signed up";
    case "drive":
      return `Drive · ${mins(d.minutes)}`;
    case "charge":
      return [`Charge · ${mins(d.minutes)}`, str(d.state).replace(/_/g, " ")].filter(Boolean).join(" · ");
    case "import": {
      const state = d.failed ? "failed" : d.undone ? "undone" : d.finished ? `${count(d.drives, "drive", "drives")}, ${count(d.charges, "charge", "charges")}` : "running";
      return `Import from ${str(d.source) || "a file"} · ${state}`;
    }
    default:
      return it.kind;
  }
}

// What each Errors kind is called, what it means, and the users list filter that shows all of it (when one does).
// minutesText is a duration in whole minutes, as "45 min", "2 h" or "1 h 30 min".
export function minutesText(m: number): string {
  const h = Math.floor(m / 60);
  const r = m % 60;
  if (h === 0) return `${r} min`;
  return r === 0 ? `${h} h` : `${h} h ${r} min`;
}

export function errorKindInfo(kind: string, e: Pick<FleetErrors, "import_window_hours" | "no_data_after_hours" | "stuck_after_minutes">): { title: string; about: string; listPath?: string } {
  switch (kind) {
    case "reauth_needed":
      return { title: "Rivian sign-in needed", about: "Accounts whose Rivian session was rejected: nothing records until they sign in again.", listPath: "/admin/users?f=reauth" };
    case "no_data":
      return { title: "Streaming, no data", about: `Leased to a pod but nothing recorded for ${e.no_data_after_hours} h or more.`, listPath: "/admin/users?f=nodata" };
    case "import_failed":
      return { title: "Failed imports", about: `Accounts with an import that failed in the last ${Math.round(e.import_window_hours / 24)} days.` };
    case "receipts_failed":
      return { title: "Receipts sync failing", about: "Accounts whose last Rivian receipts sync ended in an error." };
    case "stuck_session":
      return {
        title: "Stuck drives or charges",
        about: `An open drive or charge not updated for ${minutesText(e.stuck_after_minutes ?? 90)} or more. The cleanup closes these only while a pod streams the account, so most mean nothing streams it now.`,
      };
    default:
      return { title: kind.replace(/_/g, " "), about: "" };
  }
}
