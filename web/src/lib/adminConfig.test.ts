import { describe as group, expect, it } from "vitest";
import { audienceValue, describe, isOn, limitNumber, limitText, purgeMode, parseIDs, purgeValue, reviewLines, sameValue, stateLabel, vehicleSetValue, wakeValue } from "./adminConfig";
import type { AdminConfigItem } from "./api";

const item = (p: Partial<AdminConfigItem>) => ({ editable: true, shape: "audience", effective: {}, malformed: false, ...p }) as AdminConfigItem;

group("admin settings rules", () => {
  it("reads on or off from the effective value only", () => {
    // Stored with a stray key: the code reads it as on for everyone, and so does the page.
    const it1 = item({ value: { all: true, note: "x" }, effective: { all: true }, warnings: ['json: unknown field "note"'] });
    expect(stateLabel(it1)).toBe("Everyone");
    expect(isOn(it1)).toBe(true);
    // The stored value would say on, but the code reads it as off: the page says off.
    const it2 = item({ value: { all: "yes" }, effective: {}, malformed: true });
    expect(stateLabel(it2)).toBe("Off (unreadable value)");
    expect(isOn(it2)).toBe(false);
    expect(stateLabel(item({ effective: { users: ["a", "b"] } }))).toBe("2 users");
    expect(stateLabel(item({ effective: {} }))).toBe("Nobody");
    expect(isOn(item({ effective: {} }))).toBe(false);
  });

  it("has no state for a listed-only setting (its own page shows it)", () => {
    expect(stateLabel(item({ editable: false, shape: "other", effective: undefined }))).toBeNull();
    expect(isOn(item({ editable: false, shape: "other" }))).toBe(false);
  });

  it("labels each shape", () => {
    expect(stateLabel(item({ shape: "vehicle_set", effective: { all: true, except: ["01-1"] } }))).toBe("Every vehicle, except 1 vehicle");
    expect(stateLabel(item({ shape: "inactive_purge", effective: { all: true, dry_run: true } }))).toBe("Dry run (counts only)");
    expect(stateLabel(item({ shape: "inactive_purge", effective: { all: true } }))).toBe("On for every eligible account");
    expect(stateLabel(item({ shape: "inactive_purge", effective: {} }))).toBe("Off");
    expect(stateLabel(item({ shape: "wake_safety", effective: { hold_asleep: { vehicles: ["01-1"] }, hold_max: "2h0m0s" } }))).toBe(
      "Hold the subscription while asleep: 1 vehicle",
    );
    expect(stateLabel(item({ shape: "wake_safety", effective: { hold_max: "2h0m0s" } }))).toBe("Off");
  });

  it("builds the values the server stores", () => {
    expect(audienceValue("everyone", ["a"])).toEqual({ all: true });
    expect(audienceValue("selected", ["b", "a"])).toEqual({ users: ["a", "b"] });
    expect(audienceValue("selected", [])).toEqual({});
    expect(purgeValue(true, "everyone", [])).toEqual({ dry_run: true, all: true });
    expect(vehicleSetValue({ all: true, vehicles: ["01-2"], except: ["01-9"] })).toEqual({ all: true, except: ["01-9"] });
    expect(wakeValue({ rest_quiet: {}, hold_asleep: { vehicles: ["01-1"] }, hold_max: " 1h " })).toEqual({ hold_asleep: { vehicles: ["01-1"] }, hold_max: "1h" });
    expect(parseIDs("01-1\n01-2, 01-1  01-3")).toEqual(["01-1", "01-2", "01-3"]);
  });

  it("marks the lines a change touches", () => {
    const r = reviewLines("inactive_purge", { dry_run: true, all: true }, { all: true });
    expect(r).toEqual([
      { before: "Mode: dry run", after: "Mode: acts", changed: true },
      { before: "Accounts: every eligible account", after: "Accounts: every eligible account", changed: false },
    ]);
    expect(describe("audience", { users: ["a"] })).toEqual(["On for: 1 user"]);
  });

  it("names who is added and removed, so a swap with the same count shows", () => {
    const name = (id: string) => ({ a: "Ann", b: "Bob" })[id] ?? id;
    expect(reviewLines("audience", { users: ["a"] }, { users: ["b"] }, name)).toEqual([
      { before: "On for: 1 user", after: "On for: 1 user", changed: false },
      { before: "Users removed: Ann", after: "", changed: true },
      { before: "", after: "Users added: Bob", changed: true },
    ]);
    expect(reviewLines("vehicle_set", { vehicles: ["01-1"] }, { vehicles: ["01-2"] }).filter((r) => r.changed)).toEqual([
      { before: "Vehicles removed: 01-1", after: "", changed: true },
      { before: "", after: "Vehicles added: 01-2", changed: true },
    ]);
    expect(reviewLines("wake_safety", { hold_asleep: { vehicles: ["01-1"] } }, { hold_asleep: { vehicles: ["01-2"] } }).filter((r) => r.changed).map((r) => r.before + r.after)).toEqual([
      "Hold the subscription while asleep, vehicles removed: 01-1",
      "Hold the subscription while asleep, vehicles added: 01-2",
    ]);
  });

  it("says which accounts the purge acts on, and its mode", () => {
    const name = (id: string) => ({ a: "Ann", b: "Bob" })[id] ?? id;
    const r = reviewLines("inactive_purge", {}, { dry_run: true, users: ["a", "b"] }, name);
    expect(r.map((x) => [x.before, x.after, x.changed])).toEqual([
      ["Mode: off", "Mode: dry run", true],
      ["Accounts: none", "Accounts: 2 accounts", true],
      ["", "Accounts added: Ann, Bob", true],
      ["", "Would act on: Ann, Bob", false],
    ]);
    expect(reviewLines("inactive_purge", {}, { users: ["a"] }, name).at(-1)).toEqual({ before: "", after: "Acts on: Ann", changed: false });
    expect(purgeMode({})).toBe("off");
    expect(purgeMode({ dry_run: true })).toBe("off");
    expect(purgeMode({ dry_run: true, all: true })).toBe("dry run");
    expect(purgeMode({ users: ["a"] })).toBe("acts");
  });

  it("compares values regardless of key order and absent keys", () => {
    expect(sameValue({ all: true, users: undefined }, { all: true })).toBe(true);
    expect(sameValue({ b: 1, a: [1] }, { a: [1], b: 1 })).toBe(true);
    expect(sameValue({ all: true }, {})).toBe(false);
  });

  it("reads the kill switch, switches and limits that moved into the registry", () => {
    const it = (shape: "kill_switch" | "switch" | "limit", effective: unknown, extra: Record<string, unknown> = {}) => ({ editable: true, shape, effective, ...extra });
    expect(stateLabel(it("kill_switch", { paused: true, reason: "Rivian is blocking us" }))).toBe("Paused: Rivian is blocking us");
    expect(stateLabel(it("kill_switch", { paused: false }))).toBe("Calls flowing");
    expect(isOn(it("kill_switch", { paused: true }))).toBe(true);
    expect(isOn(it("kill_switch", {}))).toBe(false);
    // Unreadable is not "off" for the kill switch: each pod keeps the last value it read.
    expect(stateLabel({ ...it("kill_switch", {}), malformed: true })).toMatch(/^Unknown/);
    expect(stateLabel(it("switch", { enabled: true }))).toBe("On");
    expect(stateLabel(it("switch", {}))).toBe("Off");
    expect(stateLabel(it("limit", { limit: 150 }, { limit_field: "limit" }))).toBe("150");
    expect(stateLabel(it("limit", { limit: 0 }, { limit_field: "limit" }))).toBe("0 (signups blocked)");
    expect(stateLabel(it("limit", { daily_limit: 0 }, { limit_field: "daily_limit" }))).toBe("No cap");
    expect(limitText("daily_limit", { daily_limit: 200 })).toBe("200 a day");
    expect(reviewLines("limit", { limit: 100 }, { limit: 150 }, undefined, "limit").map((r) => [r.before, r.after, r.changed])).toEqual([["Limit: 100", "Limit: 150", true]]);
    expect(describe("kill_switch", { paused: true, reason: "x" })).toEqual(["Rivian calls: paused", "Reason: x"]);
  });

  it("takes a typed limit only as a whole number the server accepts", () => {
    expect(limitNumber(" 1,500 ")).toBe(1500);
    expect(limitNumber("0")).toBe(0);
    expect(limitNumber("-1")).toBeNull();
    expect(limitNumber("1.5")).toBeNull();
    expect(limitNumber("")).toBeNull();
    expect(limitNumber("1000001")).toBeNull();
  });
});
