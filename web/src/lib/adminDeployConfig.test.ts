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
