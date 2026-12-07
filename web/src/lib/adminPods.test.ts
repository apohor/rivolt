import { describe, expect, it } from "vitest";
import { podNotes, podSummary, type AdminPod, type AdminPods } from "./adminPods";

const pod = (more: Partial<AdminPod>): AdminPod => ({ pod: "p", draining: false, vehicles: 0, accounts: 0, moved_in: 0, late: 0, seen_at: "2026-12-07T03:00:00Z", ...more });
const pods = (list: AdminPod[]): AdminPods => ({ pods: list, unheld: 0, seen_within_seconds: 120, moved_within_hours: 1 });

describe("podSummary", () => {
  it("counts running pods only (registered, not draining) for the even split", () => {
    const s = podSummary(pods([pod({ pod: "a", vehicles: 5 }), pod({ pod: "b", vehicles: 2 }), pod({ pod: "c", draining: true }), pod({ pod: "d", vehicles: 1, seen_at: undefined })]));
    expect(s).toEqual({ vehicles: 8, running: 2, even: 4 });
  });
  it("has no split with no running pod", () => {
    expect(podSummary(pods([]))).toEqual({ vehicles: 0, running: 0, even: 0 });
    expect(podSummary(pods([pod({ draining: true, vehicles: 3 })]))).toEqual({ vehicles: 3, running: 0, even: 0 });
  });
});

describe("podNotes", () => {
  it("says draining, not registered, recently taken and late renews", () => {
    expect(podNotes(pod({}))).toEqual([]);
    expect(podNotes(pod({ draining: true, seen_at: undefined, moved_in: 2, late: 1 }))).toEqual([
      { text: "draining", tone: "info" },
      { text: "not registered", tone: "warn" },
      { text: "2 taken in the last hour", tone: "info" },
      { text: "1 lease renewed late", tone: "warn" },
    ]);
    expect(podNotes(pod({ late: 3 }))).toEqual([{ text: "3 leases renewed late", tone: "warn" }]);
  });
});
