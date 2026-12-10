import { mkdirSync, mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { gzipSync } from "node:zlib";
import { describe, expect, it } from "vitest";
// @ts-expect-error: a build-time script written as plain ESM
import { adminOnlyChunks, chunkEdges, run } from "../../scripts/bundle-total.mjs";

// A tiny build: index loads Home and AdminPage lazily; AdminPage pulls in an admin-only helper and a shared one that
// Home uses too; the admin helper loads a further admin chunk lazily. The preload table lists AdminPage's deps.
const build: Record<string, string> = {
  "index-A1.js": 'const m=__vite__mapDeps(["assets/AdminPage-B2.js","assets/adminUser-C3.js","assets/shared-D4.js"]);const r={home:()=>import(`./Home-E5.js`),admin:()=>import("./AdminPage-B2.js")};',
  "Home-E5.js": 'import{a}from"./shared-D4.js";export{a};',
  "AdminPage-B2.js": 'import{a}from"./shared-D4.js";import{u}from"./adminUser-C3.js";import"./index-A1.js";export{a,u};',
  "adminUser-C3.js": 'const l=()=>import("./adminFleet-F6.js");export{l as u};',
  "adminFleet-F6.js": "export const f=1;",
  "shared-D4.js": "export const a=1;",
  "index-G7.css": "body{}",
};
const files = Object.keys(build);
const read = (f: string) => build[f];

describe("the admin-only split of the bundle total", () => {
  it("reads static and dynamic imports, not the preload table", () => {
    expect(chunkEdges(build["index-A1.js"])).toEqual({ stat: [], dyn: ["Home-E5.js", "AdminPage-B2.js"] });
    expect(chunkEdges(build["AdminPage-B2.js"]).stat).toEqual(["shared-D4.js", "adminUser-C3.js", "index-A1.js"]);
  });
  it("counts the AdminPage chunk and what only it reaches, never a chunk drivers load", () => {
    const admin = adminOnlyChunks(files, read, ["index-A1.js", "index-G7.css"]);
    expect([...admin].sort()).toEqual(["AdminPage-B2.js", "adminFleet-F6.js", "adminUser-C3.js"]);
  });
  it("counts an admin chunk's own stylesheet as admin, and the entry's as driver", () => {
    const f2 = [...files, "AdminPage-H8.css"];
    const admin = adminOnlyChunks(f2, read, ["index-A1.js", "index-G7.css"]);
    expect([...admin].sort()).toEqual(["AdminPage-B2.js", "AdminPage-H8.css", "adminFleet-F6.js", "adminUser-C3.js"]);
  });
  it("refuses a build where the app imports AdminPage statically", () => {
    const b = { ...build, "Home-E5.js": 'import{a}from"./shared-D4.js";import"./AdminPage-B2.js";' };
    expect(() => adminOnlyChunks(files, (f: string) => b[f], ["index-A1.js"])).toThrow(/imported statically/);
  });
  it("refuses a build with no AdminPage chunk", () => {
    const rest = files.filter((f) => !f.startsWith("AdminPage"));
    expect(() => adminOnlyChunks(rest, read, ["index-A1.js"])).toThrow(/no AdminPage chunk/);
  });
});

// The command itself, on the fake build written to disk.
function writeBuild(b: Record<string, string>, baselineKB: number): { dist: string; baseline: string } {
  const dist = mkdtempSync(join(tmpdir(), "bundle-total-"));
  mkdirSync(join(dist, "assets"));
  for (const [f, src] of Object.entries(b)) writeFileSync(join(dist, "assets", f), src);
  writeFileSync(join(dist, "index.html"), '<script type="module" src="/assets/index-A1.js"></script><link rel="stylesheet" href="/assets/index-G7.css">');
  const baseline = join(dist, "baseline.json");
  writeFileSync(baseline, JSON.stringify({ commit: "test", totalGzipKB: baselineKB, initialGzipKB: 1000 }));
  return { dist, baseline };
}
const kbOf = (b: Record<string, string>, names: string[]) => names.reduce((t, f) => t + gzipSync(Buffer.from(b[f]), { level: 9 }).length / 1024, 0);
const allKB = kbOf(build, files);
const adminKB = kbOf(build, ["AdminPage-B2.js", "adminUser-C3.js", "adminFleet-F6.js"]);
function cmd(args: string[]) {
  const out: string[] = [];
  const err: string[] = [];
  const code = run(args, (l: string) => out.push(l), (l: string) => err.push(l));
  return { code, out: out.join("\n"), err: err.join("\n") };
}

describe("bundle-total.mjs run", () => {
  // The baseline equals the driver-facing total, under a tiny budget: it passes only if the admin bytes come off.
  const { dist, baseline } = writeBuild(build, allKB - adminKB);
  const tiny = "0.001";

  it("passes when the admin bytes come off the driver total and both fit", () => {
    const r = cmd([dist, "--baseline", baseline, tiny, "--admin", "60"]);
    expect(r.err).toBe("");
    expect(r.code).toBe(0);
    expect(r.out).toContain("driver-facing net change");
  });
  it("counts admin bytes in the total without --admin", () => {
    const r = cmd([dist, "--baseline", baseline, tiny]);
    expect(r.code).toBe(1);
    expect(r.err).toContain("over the +0.001 KB budget");
  });
  it("fails on the admin cap, with or without a baseline", () => {
    for (const args of [[dist, "--baseline", baseline, "60", "--admin", tiny], [dist, "--admin", tiny]]) {
      const r = cmd(args);
      expect(r.code).toBe(1);
      expect(r.err).toContain("admin-only chunks over their 0.001 KB cap");
    }
  });
  it("fails when the admin split can't be trusted", () => {
    const { dist: d } = writeBuild({ ...build, "Home-E5.js": 'import"./AdminPage-B2.js";' }, 0);
    const r = cmd([d, "--admin", "60"]);
    expect(r.code).toBe(1);
    expect(r.err).toContain("imported statically");
  });
  it.each([
    [["--admin"], "--admin needs a cap"],
    [["--admin", "x"], "--admin needs a cap"],
    [["--admin", "0"], "--admin needs a cap"],
    [["--admin", "-5"], "--admin needs a cap"],
    [["--admin", "Infinity"], "--admin needs a cap"],
    [["--admin", "--baseline", "b.json", "445"], "--admin needs a cap"],
    [["--baseline", "b.json"], "--baseline needs a file and a budget"],
    [["--baseline", "b.json", "--admin", "60"], "--baseline needs a file and a budget"],
    [["--baseline", "b.json", "NaN"], "--baseline needs a file and a budget"],
  ])("refuses %j", (args, msg) => {
    const r = cmd([dist, ...args]);
    expect(r.code).toBe(2);
    expect(r.err).toContain(msg);
  });
});
