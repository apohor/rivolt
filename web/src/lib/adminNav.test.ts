import { describe, expect, it } from "vitest";
import { ADMIN_NAV, externalLinks, legacyHashPath, sectionForPath, sectionPath } from "./adminNav";

describe("admin navigation", () => {
  it("gives every section its own path under /admin", () => {
    const items = ADMIN_NAV.flatMap((g) => g.items);
    expect(new Set(items.map((i) => i.path)).size).toBe(items.length);
    for (const i of items) {
      expect(i.path.startsWith("/admin"), i.path).toBe(true);
      expect(sectionForPath(i.path), i.path).toBe(i.id);
    }
  });

  it("maps user pages and trailing slashes", () => {
    expect(sectionForPath("/admin/")).toBe("home");
    expect(sectionForPath("/admin/users/u2")).toBe("users");
    expect(sectionForPath("/admin/config/flags/")).toBe("flags");
    expect(sectionForPath("/admin/config/")).toBe("settings");
    expect(sectionForPath("/admin/vehicles")).toBe("vehicles");
    expect(sectionForPath("/admin/activity/")).toBe("activity");
    expect(sectionForPath("/admin/errors")).toBe("errors");
  });

  it("knows no section for other paths", () => {
    for (const p of ["/admin/nope", "/admin/config/nope", "/admin/usersx", "/admin/vehicles/x", "/dr", "/"]) expect(sectionForPath(p), p).toBeNull();
  });

  it("opens old hash links at the new paths", () => {
    expect(legacyHashPath("/admin", "#operations")).toBe("/admin/config/flags");
    expect(legacyHashPath("/admin", "#ai")).toBe("/admin/config/ai");
    expect(legacyHashPath("/admin/", "#audit")).toBe("/admin/audit");
    expect(legacyHashPath("/admin", "#signups")).toBe(sectionPath("signups"));
    expect(legacyHashPath("/admin", "")).toBeNull();
    expect(legacyHashPath("/admin", "#bogus")).toBeNull();
    expect(legacyHashPath("/admin/users", "#ai")).toBeNull();
  });

  it("links the failover page on the admin host and Grafana only when configured", () => {
    expect(externalLinks("", true)).toEqual([{ label: "Failover status", href: "/dr" }]);
    expect(externalLinks("", false)).toEqual([]);
    expect(externalLinks("https://grafana.example", true).map((l) => l.label)).toEqual(["Failover status", "Grafana"]);
  });
});
