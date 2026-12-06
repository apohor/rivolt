import { describe, expect, it } from "vitest";
import { drBadge, parseDRStatus } from "./drStatus";

const ok = { status: "ok", lease_holder: "lab", lease_epoch: 4, writer: "lab", problems: [], at: "2026-12-06T20:00:00Z", ready: null };

describe("failover badge", () => {
  it("reads ok with the writer and lease", () => {
    expect(drBadge(parseDRStatus(ok))).toEqual({ tone: "ok", text: "Failover: ok, lab writes, lease lab (epoch 4)" });
  });
  it("reads attention with the first problem", () => {
    expect(drBadge(parseDRStatus({ ...ok, status: "attention", problems: ["lab report stale", "x"] }))).toEqual({
      tone: "bad",
      text: "Failover: needs attention",
      problem: "lab report stale",
    });
  });
  it("reads anything else as unavailable, never ok", () => {
    for (const b of [null, "<html>", {}, { status: "fine" }, [ok]]) expect(drBadge(parseDRStatus(b)).tone, JSON.stringify(b)).toBe("unknown");
  });
  it("keeps unknown sites and epochs out of the line", () => {
    expect(drBadge(parseDRStatus({ ...ok, writer: "moon", lease_holder: null, lease_epoch: "4" })).text).toBe("Failover: ok, no writer, no lease holder");
  });
});
