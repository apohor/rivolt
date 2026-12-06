// Plain rules for the admin "All settings" page (GET /api/admin/config, internal/adminconfig): what a
// setting's state reads as, the editor's draft for each shape, what to send, and the before/after lines
// shown before a save. Kept apart from the screen so they can be tested.
//
// On or off always comes from `effective`, the value as the running code reads it (unknown keys
// ignored, durations clamped), never from the stored value or the warnings: a stray key must not make
// a flag that is on for everyone look off.
import type { AdminConfigItem } from "./api";

export type VehicleSetValue = { all?: boolean; vehicles?: string[]; except?: string[] };
export type AudienceValue = { all?: boolean; users?: string[] };
export type PurgeValue = { dry_run?: boolean; all?: boolean; users?: string[] };
export type WakeValue = {
  capture_off?: VehicleSetValue;
  rest_quiet?: VehicleSetValue;
  hold_asleep?: VehicleSetValue;
  hold_check_every?: string;
  hold_max?: string;
};

const n = (xs: unknown[] | undefined) => xs?.length ?? 0;
const plural = (k: number, one: string, many = `${one}s`) => `${k} ${k === 1 ? one : many}`;

function audienceText(v: AudienceValue | undefined): string {
  if (v?.all) return "Everyone";
  return n(v?.users) > 0 ? plural(n(v?.users), "user") : "Nobody";
}

function vehicleSetText(v: VehicleSetValue | undefined): string {
  const ex = n(v?.except) > 0 ? `, except ${plural(n(v?.except), "vehicle")}` : "";
  if (v?.all) return `Every vehicle${ex}`;
  return n(v?.vehicles) > 0 ? `${plural(n(v?.vehicles), "vehicle")}${ex}` : "No vehicles";
}

function purgeText(v: PurgeValue | undefined): string {
  if (v?.dry_run) return "Dry run (counts only)";
  if (v?.all) return "On for every eligible account";
  return n(v?.users) > 0 ? `On for ${plural(n(v?.users), "account")}` : "Off";
}

export const WAKE_SETS = [
  { key: "capture_off", label: "Drop capture topics" },
  { key: "rest_quiet", label: "Skip REST polls while asleep" },
  { key: "hold_asleep", label: "Hold the subscription while asleep" },
] as const;

function wakeText(v: WakeValue | undefined): string {
  const on = WAKE_SETS.filter((s) => v?.[s.key]?.all || n(v?.[s.key]?.vehicles) > 0);
  return on.length === 0 ? "Off" : on.map((s) => `${s.label}: ${vehicleSetText(v?.[s.key])}`).join("; ");
}

// The short state shown on a setting's row, from what the code reads. null for a listed-only setting:
// its state is shown on the page that edits it.
export function stateLabel(it: Pick<AdminConfigItem, "editable" | "shape" | "effective" | "malformed">): string | null {
  if (!it.editable) return null;
  if (it.malformed) return "Off (unreadable value)";
  const v = it.effective as never;
  switch (it.shape) {
    case "audience":
      return audienceText(v);
    case "vehicle_set":
      return vehicleSetText(v);
    case "inactive_purge":
      return purgeText(v);
    case "wake_safety":
      return wakeText(v);
  }
  return null;
}

// Whether the setting does anything as read now (for the row's on/off styling).
export function isOn(it: Pick<AdminConfigItem, "editable" | "shape" | "effective" | "malformed">): boolean {
  if (!it.editable || it.malformed) return false;
  const label = stateLabel(it);
  return label !== null && !["Nobody", "No vehicles", "Off"].includes(label);
}

// The lines a review shows for one value: one per thing an operator decides.
export function describe(shape: AdminConfigItem["shape"], value: unknown): string[] {
  switch (shape) {
    case "audience":
      return [`On for: ${audienceText(value as AudienceValue)}`];
    case "vehicle_set":
      return [`Vehicles: ${vehicleSetText(value as VehicleSetValue)}`];
    case "inactive_purge": {
      const v = value as PurgeValue | undefined;
      return [`Mode: ${v?.dry_run ? "dry run" : "acts"}`, `Accounts: ${v?.all ? "every eligible account" : n(v?.users) > 0 ? plural(n(v?.users), "account") : "none"}`];
    }
    case "wake_safety": {
      const v = value as WakeValue | undefined;
      return [
        ...WAKE_SETS.map((s) => `${s.label}: ${vehicleSetText(v?.[s.key])}`),
        `Wake check while held: every ${v?.hold_check_every || "5m0s"}`,
        `Longest hold: ${v?.hold_max || "30m0s"}`,
      ];
    }
  }
  return [];
}

// Before and after, line by line, marking the lines that change.
export function reviewLines(shape: AdminConfigItem["shape"], before: unknown, after: unknown): { before: string; after: string; changed: boolean }[] {
  const b = describe(shape, before);
  const a = describe(shape, after);
  return a.map((line, i) => ({ before: b[i] ?? "", after: line, changed: b[i] !== line }));
}

// Vehicle ids typed one per line (or separated by commas or spaces), trimmed and de-duplicated.
export function parseIDs(text: string): string[] {
  return [...new Set(text.split(/[\s,]+/).map((s) => s.trim()).filter(Boolean))];
}

// Drop empty fields so the value sent is the one the server would store (it canonicalises too).
function cleanSet(v: VehicleSetValue): VehicleSetValue {
  const out: VehicleSetValue = {};
  if (v.all) out.all = true;
  if (!v.all && n(v.vehicles) > 0) out.vehicles = [...v.vehicles!].sort();
  if (n(v.except) > 0) out.except = [...v.except!].sort();
  return out;
}

export function audienceValue(choice: "nobody" | "selected" | "everyone", users: string[]): AudienceValue {
  if (choice === "everyone") return { all: true };
  if (choice === "selected" && users.length > 0) return { users: [...users].sort() };
  return {};
}

export function purgeValue(dryRun: boolean, choice: "nobody" | "selected" | "everyone", users: string[]): PurgeValue {
  return { ...(dryRun ? { dry_run: true } : {}), ...audienceValue(choice, users) };
}

export function vehicleSetValue(v: VehicleSetValue): VehicleSetValue {
  return cleanSet(v);
}

export function wakeValue(v: WakeValue): WakeValue {
  const out: WakeValue = {};
  for (const s of WAKE_SETS) {
    const c = cleanSet(v[s.key] ?? {});
    if (Object.keys(c).length > 0) out[s.key] = c;
  }
  if (v.hold_check_every?.trim()) out.hold_check_every = v.hold_check_every.trim();
  if (v.hold_max?.trim()) out.hold_max = v.hold_max.trim();
  return out;
}

// Same JSON, key order aside: nothing to save.
export function sameValue(a: unknown, b: unknown): boolean {
  const norm = (x: unknown): unknown =>
    Array.isArray(x)
      ? x.map(norm)
      : x && typeof x === "object"
        ? Object.fromEntries(Object.entries(x as Record<string, unknown>).filter(([, v]) => v !== undefined).sort(([p], [q]) => p.localeCompare(q)).map(([k, v]) => [k, norm(v)]))
        : x;
  return JSON.stringify(norm(a ?? {})) === JSON.stringify(norm(b ?? {}));
}
