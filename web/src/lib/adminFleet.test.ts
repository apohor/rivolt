import { describe, expect, it } from "vitest";
import { activityText, errorKindInfo, vehicleFilter, vehicleName, type ActivityItem } from "./adminFleet";

const a = (kind: ActivityItem["kind"], detail?: Record<string, unknown>): ActivityItem => ({ at: "", key: "k", kind, user_id: "u", detail });

describe("the admin fleet pages' text", () => {
  it.each([
    [a("signup"), "Signed up"],
    [a("drive", { minutes: 12 }), "Drive · 12 min"],
    [a("drive", { minutes: null }), "Drive · in progress"],
    [a("charge", { minutes: 61, state: "charging_complete" }), "Charge · 1 h 1 min · charging complete"],
    [a("charge", { minutes: 3, state: "" }), "Charge · 3 min"],
    [a("import", { source: "electrafi", finished: true, drives: 1, charges: 0 }), "Import from electrafi · 1 drive, 0 charges"],
    [a("import", { source: "teslafi", failed: true }), "Import from teslafi · failed"],
    [a("import", { source: "teslafi" }), "Import from teslafi · running"],
  ])("%j", (item, want) => expect(activityText(item)).toBe(want));

  it("reads the vehicle filter from the URL, defaulting to all", () => {
    expect(vehicleFilter("quiet")).toBe("quiet");
    expect(vehicleFilter("charging")).toBe("charging");
    expect(vehicleFilter("moon")).toBe("all");
    expect(vehicleFilter(null)).toBe("all");
  });

  it("names a vehicle by model and year", () => {
    expect(vehicleName({ model: "R1S", model_year: 2025, rivian_id: "x" })).toBe("R1S 2025");
    expect(vehicleName({ rivian_id: "x" })).toBe("Vehicle");
  });

  it("explains each error kind and links the users list filter where there is one", () => {
    const e = { import_window_hours: 168, no_data_after_hours: 2 };
    expect(errorKindInfo("reauth_needed", e).listPath).toBe("/admin/users?f=reauth");
    expect(errorKindInfo("no_data", e)).toMatchObject({ listPath: "/admin/users?f=nodata", about: expect.stringContaining("2 h") });
    expect(errorKindInfo("import_failed", e)).toMatchObject({ about: expect.stringContaining("7 days") });
    expect(errorKindInfo("import_failed", e).listPath).toBeUndefined();
    expect(errorKindInfo("receipts_failed", e).title).toBe("Receipts sync failing");
    expect(errorKindInfo("new_kind", e).title).toBe("new kind");
  });
});
