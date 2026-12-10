import { defineConfig } from "@playwright/test";

// Several worktrees can run the harness at once; each needs its own
// preview port, or one run silently tests another worktree's build.
const PORT = Number(process.env.E2E_PORT || 4173);
// E2E_LIVE_URL points the run at a deployed site (the rc smoke against preview, scripts/rc-smoke.sh): no local
// server, and stubApi (e2e/stub.ts) stubs nothing, so the specs meet the real backend. Only specs that hold against real data
// belong in that run (web/e2e/rc-smoke-live.pw.ts).
const LIVE = process.env.E2E_LIVE_URL || "";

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
    baseURL: LIVE || `http://127.0.0.1:${PORT}`,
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
    { name: "chromium", use: { browserName: "chromium" } },
    ...(process.env.E2E_WEBKIT ? [{ name: "webkit", use: { browserName: "webkit" as const }, grep: /iphone|phone|@webkit/i }] : []),
  ],
  webServer: LIVE ? undefined : {
    command: `npx vite preview --host 127.0.0.1 --port ${PORT} --strictPort`,
    url: `http://127.0.0.1:${PORT}`,
    reuseExistingServer: true,
    timeout: 60_000,
  },
});
