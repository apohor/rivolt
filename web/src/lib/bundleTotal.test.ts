import { describe, expect, it } from "vitest";
// @ts-expect-error: a build-time script written as plain ESM
import { adminOnlyChunks, chunkEdges } from "../../scripts/bundle-total.mjs";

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
  it("refuses a build where the app imports AdminPage statically", () => {
    const b = { ...build, "Home-E5.js": 'import{a}from"./shared-D4.js";import"./AdminPage-B2.js";' };
    expect(() => adminOnlyChunks(files, (f: string) => b[f], ["index-A1.js"])).toThrow(/imported statically/);
  });
  it("refuses a build with no AdminPage chunk", () => {
    const rest = files.filter((f) => !f.startsWith("AdminPage"));
    expect(() => adminOnlyChunks(rest, read, ["index-A1.js"])).toThrow(/no AdminPage chunk/);
  });
});
