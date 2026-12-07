import { afterEach, describe, expect, it, vi } from "vitest";
import { deployConfig, groupReports, groupTitle, type DeployReport } from "./adminDeployConfig";

const R = (pod: string, at: string, more: Partial<DeployReport> = {}): DeployReport => ({
  pod, site: "lab", role: "api", version: "v1", admin_only: false, demo: false, started_at: at,
  vars: [{ name: "RIVOLT_SITE", value: "lab" }, { name: "RIVOLT_KEK" }], ...more,
});

describe("groupReports", () => {
  it("folds pods with the same settings, newest group first, and names what differs", () => {
    const { groups, differing } = groupReports([
      R("api-2", "2026-12-07T01:00:00Z"),
      R("cloud-1", "2026-12-07T00:30:00Z", { site: "cloud", vars: [{ name: "RIVOLT_SITE", value: "cloud" }, { name: "RIVOLT_KEK" }, { name: "RIVOLT_LEASE_URL" }] }),
      R("api-1", "2026-12-06T23:00:00Z", { vars: [{ name: "RIVOLT_KEK" }, { name: "RIVOLT_SITE", value: "lab" }] }), // same set, another order
    ]);
    expect(groups.map((g) => g.pods.map((p) => p.pod))).toEqual([["api-2", "api-1"], ["cloud-1"]]);
    expect(groups[0].latest).toBe("2026-12-07T01:00:00Z");
    expect([...differing].sort()).toEqual(["RIVOLT_LEASE_URL", "RIVOLT_SITE"]); // a value differs; one is set in one group only
  });
  it("tells a hidden value from a shown one, and a version or mode change makes its own group", () => {
    const { groups, differing } = groupReports([
      R("a", "2026-12-07T01:00:00Z", { vars: [{ name: "RIVOLT_X" }] }),
      R("b", "2026-12-07T00:00:00Z", { vars: [{ name: "RIVOLT_X", value: "" }] }),
      R("c", "2026-12-07T00:00:00Z", { version: "v2", vars: [{ name: "RIVOLT_X" }] }),
      R("d", "2026-12-07T00:00:00Z", { admin_only: true, vars: [{ name: "RIVOLT_X" }] }),
    ]);
    expect(groups).toHaveLength(4);
    expect([...differing]).toEqual(["RIVOLT_X"]);
  });
  it("one group, or none, differs in nothing; null vars read as none", () => {
    expect(groupReports([R("a", "2026-12-07T01:00:00Z"), R("b", "2026-12-07T00:00:00Z")]).differing.size).toBe(0);
    expect(groupReports([]).groups).toEqual([]);
    expect(groupReports([R("a", "2026-12-07T01:00:00Z", { vars: null })]).groups[0].vars).toEqual([]);
  });
});

describe("current and earlier releases", () => {
  it("only the newest version per site and mode is current; an earlier release is labelled and never counts as differing", () => {
    const { groups, differing } = groupReports([
      R("api-new", "2026-12-07T01:00:00Z", { version: "v1.6.0" }),
      R("api-old", "2026-12-06T01:00:00Z", { version: "v1.5.9", vars: [{ name: "RIVOLT_SITE", value: "lab" }, { name: "RIVOLT_KEK" }, { name: "RIVOLT_RADAR", value: "1" }] }),
      R("cloud", "2026-12-06T12:00:00Z", { site: "cloud", version: "v1.5.9", vars: [{ name: "RIVOLT_SITE", value: "lab" }, { name: "RIVOLT_KEK" }] }),
      R("admin", "2026-12-05T12:00:00Z", { admin_only: true, version: "v1.5.0" }),
    ]);
    expect(groups.map((g) => [g.pods[0].pod, g.current, g.title])).toEqual([
      ["api-new", true, "lab · api · v1.6.0"],
      ["cloud", true, "cloud · api · v1.5.9"], // its own site: still current there
      ["admin", true, "lab · admin · v1.5.0"], // its own mode
      ["api-old", false, "lab · api · v1.5.9 · earlier release"],
    ]);
    expect([...differing]).toEqual([]); // RIVOLT_RADAR only on the earlier release
  });
  it("pods of one deployment that really differ are both current, with distinct titles", () => {
    const { groups, differing } = groupReports([
      R("a", "2026-12-07T01:00:00Z"),
      R("b", "2026-12-07T00:00:00Z", { vars: [{ name: "RIVOLT_SITE", value: "lab" }, { name: "RIVOLT_KEK" }, { name: "RIVOLT_DB_MAX_CONNS", value: "9" }] }),
    ]);
    expect(groups.map((g) => [g.current, g.title])).toEqual([[true, "lab · api · v1 · 1 of 2"], [true, "lab · api · v1 · 2 of 2"]]);
    expect([...differing]).toEqual(["RIVOLT_DB_MAX_CONNS"]);
  });
  it("a null value reads as hidden, like a missing one", () => {
    const { groups } = groupReports([R("a", "2026-12-07T01:00:00Z", { vars: [{ name: "RIVOLT_X", value: null }] }), R("b", "2026-12-07T00:00:00Z", { vars: [{ name: "RIVOLT_X" }] })]);
    expect(groups).toHaveLength(1);
  });
});

describe("groupTitle", () => {
  it("names site, mode and version", () => {
    expect(groupTitle({ site: "lab", role: "api", version: "v1.2.3", admin_only: false, demo: false })).toBe("lab · api · v1.2.3");
    expect(groupTitle({ site: "", role: "all", version: "", admin_only: true, demo: false })).toBe("no site · admin · unknown version");
    expect(groupTitle({ site: "cloud", role: "", version: "v1", admin_only: false, demo: true })).toBe("cloud · all (demo) · v1");
  });
});

describe("deployConfig.get", () => {
  afterEach(() => vi.restoreAllMocks());
  it("reads the admin route", async () => {
    const f = vi.spyOn(globalThis, "fetch").mockImplementation(async () => new Response(JSON.stringify({ reports: [], keep_days: 7, max: 200 }), { headers: { "Content-Type": "application/json" } }));
    await expect(deployConfig.get()).resolves.toEqual({ reports: [], keep_days: 7, max: 200 });
    expect(String(f.mock.calls[0][0])).toContain("/api/admin/config/deploy");
  });
});
