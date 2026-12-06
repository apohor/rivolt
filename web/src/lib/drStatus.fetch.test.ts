// @vitest-environment node
import { createServer, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { DR_TIMEOUT_MS, fetchDRStatus } from "./drStatus";

// A real server that accepts the request and never answers: the read must give up on its own and read as unavailable.
let server: Server;
let url = "";
beforeAll(async () => {
  server = createServer(() => {});
  await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
  url = `http://127.0.0.1:${(server.address() as AddressInfo).port}/dr/status.json`;
});
afterAll(() => {
  server.closeAllConnections();
  server.close();
});

describe("fetchDRStatus", () => {
  it("has a timeout under the 30 s poll", () => {
    expect(DR_TIMEOUT_MS).toBeGreaterThan(0);
    expect(DR_TIMEOUT_MS).toBeLessThan(30_000);
  });
  it("gives up on a server that never answers and reads unavailable", async () => {
    const t0 = Date.now();
    expect(await fetchDRStatus(undefined, { url, timeoutMs: 300 })).toBeNull();
    expect(Date.now() - t0).toBeLessThan(5_000);
  });
  it("stops when the caller aborts, before the timeout", async () => {
    const ctl = new AbortController();
    const t0 = Date.now();
    const p = fetchDRStatus(ctl.signal, { url, timeoutMs: 20_000 });
    setTimeout(() => ctl.abort(), 100);
    expect(await p).toBeNull();
    expect(Date.now() - t0).toBeLessThan(5_000);
  });
});
