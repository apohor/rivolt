// @vitest-environment node
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

// public/sw.js runs in a fake worker scope: which GETs does it answer itself (respondWith) and which go straight to the network?
// /dr and /dr/* are the failover Worker's: a cached status.json would show a stale "ok", and a cached /dr page would become the offline shell.
const src = readFileSync(fileURLToPath(new URL("../public/sw.js", import.meta.url)), "utf8");
const ORIGIN = "https://admin.rivolt.dev";

function handles(path: string, mode = "cors"): boolean {
  const listeners: Record<string, (e: unknown) => void> = {};
  const self = { location: { origin: ORIGIN }, addEventListener: (t: string, f: (e: unknown) => void) => (listeners[t] = f) };
  const never = () => new Promise(() => {});
  const caches = { match: never, open: never, keys: never, delete: never };
  new Function("self", "caches", "fetch", src)(self, caches, never);
  let answered = false;
  listeners.fetch({ request: { method: "GET", url: ORIGIN + path, mode }, respondWith: () => (answered = true) });
  return answered;
}

describe("service worker", () => {
  it("leaves /dr and /dr/* to the network", () => {
    expect(handles("/dr/status.json")).toBe(false);
    expect(handles("/dr", "navigate")).toBe(false);
    expect(handles("/dr/", "navigate")).toBe(false);
    expect(handles("/dr/anything")).toBe(false);
  });
  it("still answers the app's own pages and assets, including /dr-like names", () => {
    expect(handles("/admin", "navigate")).toBe(true);
    expect(handles("/assets/index-abc.js")).toBe(true);
    expect(handles("/drive", "navigate")).toBe(true);
    expect(handles("/dr.json")).toBe(true);
  });
  it("leaves /api/* to the network", () => {
    expect(handles("/api/admin/config")).toBe(false);
  });
});
