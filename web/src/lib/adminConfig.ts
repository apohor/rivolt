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
export type KillSwitchValue = { paused?: boolean; reason?: string };
export type SwitchValue = { enabled?: boolean };
export type LimitValue = Record<string, number | undefined>;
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

function purgeActs(v: PurgeValue | undefined): boolean {
  return !!v?.all || n(v?.users) > 0;
}

function purgeText(v: PurgeValue | undefined): string {
  if (!purgeActs(v)) return "Off";
  if (v?.dry_run) return "Dry run (counts only)";
  if (v?.all) return "On for every eligible account";
  return `On for ${plural(n(v?.users), "account")}`;
}

// Mode of the purge: off (no accounts), dry run (counts only), or acts (warns and deletes).
export function purgeMode(v: PurgeValue | undefined): "off" | "dry run" | "acts" {
  if (!purgeActs(v)) return "off";
  return v?.dry_run ? "dry run" : "acts";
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

function killText(v: KillSwitchValue | undefined): string {
  return v?.paused ? `Paused${v.reason ? `: ${v.reason}` : ""}` : "Calls flowing";
}

// A limit's number in words. The field is the entry's limit_field; the signup cap's zero blocks signups, the AI cap's means none.
export function limitText(field: string | undefined, v: LimitValue | undefined): string {
  const k = v?.[field ?? ""] ?? 0;
  if (field === "daily_limit") return k <= 0 ? "No cap" : `${k.toLocaleString()} a day`;
  return k <= 0 ? "0 (signups blocked)" : k.toLocaleString();
}

// A limit typed into the editor: a whole number from 0 to 1,000,000 (the server's bounds), or null.
export function limitNumber(text: string): number | null {
  const t = text.trim().replace(/[,_\s]/g, "");
  if (!/^\d+$/.test(t)) return null;
  const n = Number(t);
  return n <= 1_000_000 ? n : null;
}

// The short state shown on a setting's row, from what the code reads. null for a listed-only setting:
// its state is shown on the page that edits it.
export function stateLabel(it: Pick<AdminConfigItem, "editable" | "shape" | "effective" | "malformed" | "limit_field">): string | null {
  if (!it.editable) return null;
  // A kill switch that doesn't decode is not off: every pod keeps the last value it read.
  if (it.malformed) return it.shape === "kill_switch" ? "Unknown (unreadable value: each pod keeps the last one it read)" : "Off (unreadable value)";
  const v = it.effective as never;
  switch (it.shape) {
    case "kill_switch":
      return killText(v);
    case "switch":
      return (v as SwitchValue | undefined)?.enabled ? "On" : "Off";
    case "limit":
      return limitText(it.limit_field, v);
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
export function isOn(it: Pick<AdminConfigItem, "editable" | "shape" | "effective" | "malformed" | "limit_field">): boolean {
  if (!it.editable || it.malformed) return false;
  // The kill switch is "on" (styled as acting) while it pauses calls; a limit always applies.
  if (it.shape === "kill_switch") return !!(it.effective as KillSwitchValue | undefined)?.paused;
  if (it.shape === "limit") return true;
  const label = stateLabel(it);
  return label !== null && !["Nobody", "No vehicles", "Off"].includes(label);
}

// The lines a review shows for one value: one per thing an operator decides.
export function describe(shape: AdminConfigItem["shape"], value: unknown, limitField?: string): string[] {
  switch (shape) {
    case "kill_switch": {
      const v = value as KillSwitchValue | undefined;
      return [`Rivian calls: ${v?.paused ? "paused" : "flowing"}`, `Reason: ${v?.reason || "none"}`];
    }
    case "switch":
      return [`On: ${(value as SwitchValue | undefined)?.enabled ? "yes" : "no"}`];
    case "limit":
      return [`Limit: ${limitText(limitField, value as LimitValue | undefined)}`];
    case "audience":
      return [`On for: ${audienceText(value as AudienceValue)}`];
    case "vehicle_set":
      return [`Vehicles: ${vehicleSetText(value as VehicleSetValue)}`];
    case "inactive_purge": {
      const v = value as PurgeValue | undefined;
      return [`Mode: ${purgeMode(v)}`, `Accounts: ${v?.all ? "every eligible account" : n(v?.users) > 0 ? plural(n(v?.users), "account") : "none"}`];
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

export type ReviewLine = { before: string; after: string; changed: boolean };

// The ids added to and removed from a list.
export function listChange(before: string[] | undefined, after: string[] | undefined): { added: string[]; removed: string[] } {
  const b = new Set(before ?? []);
  const a = new Set(after ?? []);
  return { added: [...a].filter((x) => !b.has(x)).sort(), removed: [...b].filter((x) => !a.has(x)).sort() };
}

// The lists a value names, by what the review calls them (users by name, vehicles by id).
function lists(shape: AdminConfigItem["shape"], value: unknown): { label: string; ids: string[]; users: boolean }[] {
  const v = (value ?? {}) as Record<string, unknown>;
  const ids = (x: unknown) => (Array.isArray(x) ? (x as string[]) : []);
  switch (shape) {
    case "audience":
      return [{ label: "Users", ids: v.all ? [] : ids(v.users), users: true }];
    case "inactive_purge":
      return [{ label: "Accounts", ids: v.all ? [] : ids(v.users), users: true }];
    case "vehicle_set":
      return [
        { label: "Vehicles", ids: v.all ? [] : ids(v.vehicles), users: false },
        { label: "Except", ids: ids(v.except), users: false },
      ];
    case "wake_safety":
      return WAKE_SETS.flatMap((s) => {
        const set = (v[s.key] ?? {}) as VehicleSetValue;
        return [
          { label: `${s.label}, vehicles`, ids: set.all ? [] : set.vehicles ?? [], users: false },
          { label: `${s.label}, except`, ids: set.except ?? [], users: false },
        ];
      });
  }
  return [];
}

// Before and after, line by line, marking the lines that change; then, for each list that changes,
// who or what is added and removed (a swap keeps the count, so counts alone would hide it). Users show
// by name when name() knows them.
export function reviewLines(shape: AdminConfigItem["shape"], before: unknown, after: unknown, name: (id: string) => string = (id) => id, limitField?: string): ReviewLine[] {
  const b = describe(shape, before, limitField);
  const a = describe(shape, after, limitField);
  const out: ReviewLine[] = a.map((line, i) => ({ before: b[i] ?? "", after: line, changed: b[i] !== line }));
  const bl = lists(shape, before);
  const al = lists(shape, after);
  al.forEach((l, i) => {
    const { added, removed } = listChange(bl[i]?.ids, l.ids);
    const show = (xs: string[]) => xs.map((x) => (l.users ? name(x) : x)).join(", ");
    if (removed.length > 0) out.push({ before: `${l.label} removed: ${show(removed)}`, after: "", changed: true });
    if (added.length > 0) out.push({ before: "", after: `${l.label} added: ${show(added)}`, changed: true });
  });
  if (shape === "inactive_purge") {
    const v = (after ?? {}) as PurgeValue;
    if (!v.all && n(v.users) > 0) out.push({ before: "", after: `${v.dry_run ? "Would act on" : "Acts on"}: ${v.users!.map(name).join(", ")}`, changed: false });
  }
  return out;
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
