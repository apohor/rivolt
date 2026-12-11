import fs from "node:fs";
import { defineConfig } from "@playwright/test";

// Several worktrees can run the harness at once; each needs its own
// preview port, or one run silently tests another worktree's build.
const PORT = Number(process.env.E2E_PORT || 4173);
// E2E_LIVE_URL points the run at a deployed site (the rc smoke against preview, scripts/rc-smoke.sh): no local
// server, and stubApi (e2e/stub.ts) stubs nothing, so the specs meet the real backend. Only specs that hold against real data
// belong in that run (web/e2e/rc-smoke-live.pw.ts).
const LIVE = process.env.E2E_LIVE_URL || "";

// Dark is the main colour scheme. Pull requests run the dark test of each light/dark pair only; main and the nightly
// run run both. Two passes over the same config (scripts/e2e-dark-only.sh):
//   E2E_LIST_TITLES=<file>: `playwright test --list` records every test's grep title ("<project> <file> <titles> <tags>").
//   E2E_DARK_ONLY=<file>:   a test whose title says light is left out when the same title with dark is in <file>.
// A light test with no dark twin (a light-only check) still runs. Playwright calls a project's grepInvert with each
// test's grep title, so a RegExp whose test() does the lookup filters on the whole suite without a tag on every test.
const swapScheme = (v: string) => v.replace(/\b(light|Light|LIGHT)\b/g, (m) => ({ light: "dark", Light: "Dark", LIGHT: "DARK" })[m] as string);
class TitleRecorder extends RegExp {
  file = "";
  test(v: string) {
    fs.appendFileSync(this.file, v + "\n");
    return false;
  }
}
class LightTwin extends RegExp {
  titles = new Set<string>();
  test(v: string) {
    if (!/\b(light|Light|LIGHT)\b/.test(v)) return false;
    return this.titles.has(swapScheme(v));
  }
}
function themeFilter(): RegExp | undefined {
  if (process.env.E2E_LIST_TITLES) {
    const r = new TitleRecorder("record");
    r.file = process.env.E2E_LIST_TITLES;
    return r;
  }
  if (process.env.E2E_DARK_ONLY) {
    const r = new LightTwin("light");
    r.titles = new Set(fs.readFileSync(process.env.E2E_DARK_ONLY, "utf8").split("\n").filter(Boolean));
    return r;
  }
  return undefined;
}
const grepInvert = themeFilter();
const BASE_URL = LIVE || `http://127.0.0.1:${PORT}`;

// Smoke + screenshot harness. Serves the built SPA with `vite preview`
// and stubs every /api/* call in the specs (see e2e/stub.ts), so it
// needs no backend and no real data. Chromium only.
export default defineConfig({
  testDir: "./e2e",
  testMatch: "**/*.pw.ts",
  fullyParallel: true,
  // CI: one retry (a flaky pass shows as "flaky" in the report and the job summary), E2E_WORKERS
  // workers per shard (default four, the runner's four vCPUs), an HTML report to upload next to the
  // screenshots, and a JSON report (e2e-results/results.json) for the job summary's flaky count and
  // the per-spec timings that balance the shards (scripts/e2e-timings.mjs, scripts/e2e-shard.mjs).
  retries: process.env.CI ? 1 : 0,
  workers: process.env.CI ? Number(process.env.E2E_WORKERS || 4) : undefined,
  reporter: process.env.CI
    ? [["list"], ["html", { open: "never", outputFolder: "playwright-report" }], ["json", { outputFile: "e2e-results/results.json" }]]
    : [["list"]],
  outputDir: "./e2e/__results__",
  use: {
    baseURL: BASE_URL,
    // The app is Dark by default (src/lib/theme.ts). Specs that pick an OS colorScheme mean the page to follow it, so every context starts
    // on Auto (rivolt.theme = "system"); a spec that sets rivolt.theme itself still wins. The default itself is checked with an empty
    // storageState (theme.pw.ts, demo-detail.pw.ts).
    storageState: { cookies: [], origins: [{ origin: new URL(BASE_URL).origin, localStorage: [{ name: "rivolt.theme", value: "system" }] }] },
    // CI keeps a screenshot of every failed attempt and a trace of the retry of a failed test in e2e/__results__ (uploaded with the report);
    // a green test leaves neither. Not "retain-on-failure": that records a trace for every test and discards it on a pass, which took each
    // chromium test from about 0.59 s to 0.80 s of wall time (the Playwright step from about 320 s to 440 s a shard, Dec 3 to Dec 10).
    ...(process.env.CI ? { trace: "on-first-retry" as const, screenshot: "only-on-failure" as const } : {}),
  },
  // Chromium runs everything. WebKit (the engine behind iPhone Safari, where
  // users are) runs the phone specs only, and only where it is installed:
  // CI sets E2E_WEBKIT=1; a laptop without the WebKit download is not asked
  // to run it. Select one with --project=chromium|webkit.
  projects: [
    { name: "chromium", use: { browserName: "chromium" }, ...(grepInvert ? { grepInvert } : {}) },
    ...(process.env.E2E_WEBKIT ? [{ name: "webkit", use: { browserName: "webkit" as const }, grep: /iphone|phone|@webkit/i, ...(grepInvert ? { grepInvert } : {}) }] : []),
  ],
  webServer: LIVE ? undefined : {
    command: `npx vite preview --host 127.0.0.1 --port ${PORT} --strictPort`,
    url: `http://127.0.0.1:${PORT}`,
    reuseExistingServer: true,
    timeout: 60_000,
  },
});
