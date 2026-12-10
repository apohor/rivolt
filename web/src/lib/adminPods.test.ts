import { describe, expect, it } from "vitest";
import { isRunning, podNotes, podsLine, podSummary, podTone, summaryLine, type AdminPod, type AdminPods } from "./adminPods";

const pod = (more: Partial<AdminPod>): AdminPod => ({ pod: "p", draining: false, vehicles: 0, accounts: 0, moved_in: 0, late: 0, seen_at: "2026-12-07T03:00:00Z", ...more });
const pods = (list: AdminPod[]): AdminPods => ({ pods: list, unheld: 0, seen_within_seconds: 120, moved_within_hours: 1 });

describe("podSummary", () => {
  it("counts running pods only (registered, not draining) for the even split", () => {
    const s = podSummary(pods([pod({ pod: "a", vehicles: 5 }), pod({ pod: "b", vehicles: 2 }), pod({ pod: "c", draining: true }), pod({ pod: "d", vehicles: 1, seen_at: undefined })]));
    expect(s).toEqual({ vehicles: 8, running: 2, elsewhere: 1, even: 4 });
  });
  it("has no split with no running pod", () => {
    expect(podSummary(pods([]))).toEqual({ vehicles: 0, running: 0, elsewhere: 0, even: 0 });
    expect(podSummary(pods([pod({ draining: true, vehicles: 3 })]))).toEqual({ vehicles: 3, running: 0, elsewhere: 3, even: 0 });
  });
  it("does not count a stale pod as running", () => {
    expect(isRunning(pod({ stale: true }))).toBe(false);
    expect(podSummary(pods([pod({ pod: "a", vehicles: 2 }), pod({ pod: "s", vehicles: 1, stale: true })]))).toEqual({ vehicles: 3, running: 1, elsewhere: 1, even: 3 });
  });
});

describe("summaryLine", () => {
  it("names the split, and what sits on pods that are leaving", () => {
    expect(summaryLine({ vehicles: 8, running: 2, elsewhere: 0, even: 4 })).toBe("8 vehicles on 2 running pods, even split 4 each");
    expect(summaryLine({ vehicles: 1, running: 1, elsewhere: 0, even: 1 })).toBe("1 vehicle on 1 running pod");
    expect(summaryLine({ vehicles: 9, running: 2, elsewhere: 1, even: 5 })).toBe("9 vehicles: 8 on 2 running pods, 1 on draining, stale or unregistered pods; even split 5 each");
    expect(summaryLine({ vehicles: 3, running: 0, elsewhere: 3, even: 0 })).toBe("3 vehicles: 0 on 0 running pods, 3 on draining, stale or unregistered pods");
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
    const now = Date.parse("2026-12-07T03:10:00Z");
    expect(podNotes(pod({ stale: true }), now)).toEqual([{ text: "stopped registering, last seen 10m ago", tone: "warn" }]);
    expect(podNotes(pod({ stale: true, seen_at: undefined }), now)).toEqual([{ text: "not registered", tone: "warn" }]);
  });
});

describe("podsLine", () => {
  it("puts vehicles that lost their pod first, then no running pod, then pods to look at", () => {
    expect(podsLine({ ...pods([pod({ vehicles: 2 }), pod({ late: 1 })]), unheld: 2 })).toMatchObject({ tone: "bad", text: "2 vehicles are not streamed", toVehicles: true });
    expect(podsLine(pods([pod({ vehicles: 3, draining: true })]))).toMatchObject({ tone: "bad", text: "No running pod" });
    const l = podsLine(pods([pod({ pod: "a", vehicles: 2 }), pod({ pod: "b", vehicles: 1, late: 1 })]));
    expect(l).toMatchObject({ tone: "warn", text: "1 pod needs a look" });
    expect(l.detail).toContain("b: 1 lease renewed late");
  });
  it("is OK with every pod fine, draining included, and says when none streams", () => {
    expect(podsLine(pods([pod({ pod: "a", vehicles: 2 }), pod({ pod: "c", draining: true })]))).toMatchObject({ tone: "ok", text: "Streaming looks OK" });
    expect(podsLine(pods([]))).toMatchObject({ tone: "warn", text: "No pod is streaming", detail: "No vehicle lost its pod in the last hour." });
  });
  it("marks a draining pod apart, and LOOK only for a pod that needs one", () => {
    expect(podTone(pod({}))).toBe("ok");
    expect(podTone(pod({ draining: true }))).toBe("unknown");
    expect(podTone(pod({ draining: true, late: 1 }))).toBe("warn");
    expect(podTone(pod({ seen_at: undefined }))).toBe("warn");
  });
});
