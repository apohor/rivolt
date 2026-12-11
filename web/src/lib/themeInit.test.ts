import { describe, expect, it } from "vitest";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";

// public/theme-init.js runs before first paint: on the admin hosts it never sets light.
const src = fs.readFileSync(path.join(__dirname, "../../public/theme-init.js"), "utf8");

function run(hostname: string, pathname = "/") {
  const attrs: Record<string, string> = {};
  const meta = { setAttribute: () => {} };
  const ctx = {
    location: { hostname, pathname },
    localStorage: { getItem: (k: string) => ({ "rivolt.theme": "light", "rivolt.money_tab_enabled": "1" })[k] ?? null },
    window: { matchMedia: () => ({ matches: true }) },
    document: { documentElement: { setAttribute: (k: string, v: string) => (attrs[k] = v) }, querySelector: () => meta },
  };
  vm.runInNewContext(src, ctx);
  return attrs["data-theme"];
}

describe("theme-init.js", () => {
  it("sets light on the public app", () => expect(run("rivolt.dev")).toBe("light"));
  it("stays dark on the admin hosts", () => {
    expect(run("admin.rivolt.dev")).toBeUndefined();
    expect(run("admin-preview.rivolt.dev")).toBeUndefined();
    expect(run("admin.rivolt.dev", "/privacy")).toBeUndefined();
  });
});
