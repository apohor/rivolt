import { describe, expect, it } from "vitest";
import { DR_STALE_MS, drBadge, parseDRStatus } from "./drStatus";

const ok = { status: "ok", lease_holder: "lab", lease_epoch: 4, writer: "lab", problems: [], at: "2026-12-06T20:00:00Z", ready: null };
const NOW = Date.parse("2026-12-06T20:00:30Z");

describe("failover badge", () => {
  it("reads ok with the writer and lease", () => {
    expect(drBadge(parseDRStatus(ok), NOW)).toEqual({ tone: "ok", text: "Failover: ok, lab writes, lease lab (epoch 4)" });
  });
  it("reads attention with the first problem", () => {
    expect(drBadge(parseDRStatus({ ...ok, status: "attention", problems: ["lab report is 240 s old", "x"] }), NOW)).toEqual({
      tone: "bad",
      text: "Failover: needs attention",
      problem: "lab report is 240 s old",
    });
  });
  it("reads anything else as unavailable, never ok", () => {
    for (const b of [null, "<html>", {}, { status: "fine" }, [ok]]) expect(drBadge(parseDRStatus(b), NOW).tone, JSON.stringify(b)).toBe("unknown");
  });
  it("keeps unknown sites and epochs out of the line", () => {
    expect(drBadge(parseDRStatus({ ...ok, writer: "moon", lease_holder: null, lease_epoch: "4" }), NOW).text).toBe("Failover: ok, no writer, no lease holder");
  });
  it("says ok only while the body is inside the Worker's 120 s limit", () => {
    const at = Date.parse(ok.at);
    expect(drBadge(parseDRStatus(ok), at + DR_STALE_MS).tone).toBe("ok");
    expect(drBadge(parseDRStatus(ok), at + DR_STALE_MS + 1000)).toEqual({ tone: "unknown", text: "Failover status unavailable", problem: "the status is 121 s old" });
    expect(drBadge(parseDRStatus(ok), at - DR_STALE_MS - 1000).tone).toBe("unknown");
  });
  it("reads a missing or unreadable at as unavailable, never ok", () => {
    for (const at of [undefined, "", "yesterday", 1733515200]) {
      expect(drBadge(parseDRStatus({ ...ok, at }), NOW), String(at)).toEqual({ tone: "unknown", text: "Failover status unavailable", problem: "the status has no time" });
    }
  });
  it("keeps attention red whatever its age", () => {
    expect(drBadge(parseDRStatus({ ...ok, status: "attention", at: undefined, problems: ["p"] }), NOW).tone).toBe("bad");
  });
  it("shows ready as a note on an ok badge, never as an alert", () => {
    expect(drBadge(parseDRStatus({ ...ok, ready: "take" }), NOW)).toEqual({ tone: "ok", text: "Failover: ok, lab writes, lease lab (epoch 4)", note: "take to cloud ready" });
    expect(drBadge(parseDRStatus({ ...ok, ready: "back" }), NOW).note).toBe("back to lab ready");
    expect(drBadge(parseDRStatus({ ...ok, ready: "drop" }), NOW).note).toBeUndefined();
  });
});
