import { describe, expect, it } from "vitest";
import { ADMIN_PAGES, PHONE_BAR, externalLinks, pageForSection, redirectPath, sectionForPath, sectionPath } from "./adminNav";

describe("admin navigation", () => {
  it("has six pages, and every tab has its own path under /admin", () => {
    expect(ADMIN_PAGES.map((p) => p.label)).toEqual(["Status", "Problems", "People", "Fleet", "Settings", "Audit"]);
    const tabs = ADMIN_PAGES.flatMap((p) => p.tabs);
    expect(new Set(tabs.map((t) => t.path)).size).toBe(tabs.length);
    for (const p of ADMIN_PAGES) {
      expect(p.tabs[0].path, p.id).toBe(p.path); // a page opens at its first tab
      for (const t of p.tabs) {
        expect(t.path.startsWith("/admin"), t.path).toBe(true);
        expect(sectionForPath(t.path), t.path).toBe(t.id);
        expect(pageForSection(t.id).id).toBe(p.id);
        expect(redirectPath(t.path), t.path).toBeNull(); // a current path never redirects
      }
    }
    expect(PHONE_BAR).toHaveLength(4);
  });

  it("maps user pages and trailing slashes", () => {
    expect(sectionForPath("/admin/")).toBe("status");
    expect(sectionForPath("/admin/users/u2")).toBe("users");
    expect(pageForSection("users").label).toBe("People");
    expect(sectionForPath("/admin/settings/flags/")).toBe(null); // gone: it redirects to Runtime
    expect(sectionForPath("/admin/fleet/")).toBe("pods");
    expect(sectionForPath("/admin/fleet/activity/")).toBe("activity");
  });

  it("knows no section for other paths", () => {
    for (const p of ["/admin/nope", "/admin/settings/nope", "/admin/usersx", "/admin/fleet/x", "/dr", "/"]) expect(sectionForPath(p), p).toBeNull();
  });

  it("sends every URL from before the six pages to its new place, keeping the query", () => {
    const cases: [string, string][] = [
      ["/admin/vehicles", "/admin/fleet/vehicles"],
      ["/admin/activity/", "/admin/fleet/activity"],
      ["/admin/errors", "/admin/problems"],
      ["/admin/config", "/admin/settings"],
      ["/admin/config/flags", "/admin/settings"],
      ["/admin/settings/flags", "/admin/settings"],
      ["/admin/config/ai", "/admin/settings/ai"],
      ["/admin/config/tuning", "/admin/settings/tuning"],
      ["/admin/config/deploy", "/admin/settings/deploy"],
    ];
    for (const [from, to] of cases) {
      expect(redirectPath(from), from).toBe(to);
      expect(sectionForPath(to), to).not.toBeNull();
    }
    expect(redirectPath("/admin/config", "?revert=12")).toBe("/admin/settings?revert=12");
    expect(redirectPath("/admin/users", "?f=reauth")).toBeNull();
  });

  it("opens old hash links at the new paths", () => {
    expect(redirectPath("/admin", "", "#operations")).toBe("/admin/settings");
    expect(redirectPath("/admin", "", "#ai")).toBe("/admin/settings/ai");
    expect(redirectPath("/admin/", "", "#audit")).toBe("/admin/audit");
    expect(redirectPath("/admin", "", "#signups")).toBe(sectionPath("signups"));
    expect(redirectPath("/admin", "", "#home")).toBe("/admin"); // drops the hash
    expect(redirectPath("/admin", "", "")).toBeNull();
    expect(redirectPath("/admin", "", "#bogus")).toBeNull();
    expect(redirectPath("/admin/users", "", "#ai")).toBeNull();
  });

  it("links the failover page on the admin host and Grafana only when configured", () => {
    expect(externalLinks("", true)).toEqual([{ label: "Failover status", href: "/dr" }]);
    expect(externalLinks("", false)).toEqual([]);
    expect(externalLinks("https://grafana.example", true).map((l) => l.label)).toEqual(["Failover status", "Grafana"]);
  });
});
