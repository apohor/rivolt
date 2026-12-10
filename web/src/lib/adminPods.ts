import { agoFrom } from "./adminFormat";
import { api } from "./api";

// The Vehicles page's "Streaming by pod" (GET /api/admin/fleet/pods): how the streamed vehicles are split across
// the pods now, from the lease tables the pods keep. Counts and pod names only. Kept out of api.ts so none of it
// ships in the driver bundle.

export type AdminPod = {
  pod: string;
  generation?: string;
  started_at?: string;
  seen_at?: string; // absent: the pod holds leases but has not registered (an older release, or it just started)
  draining: boolean;
  vehicles: number;
  accounts: number;
  moved_in: number; // of vehicles, taken within moved_within_hours
  late: number; // of vehicles, past half their lease lifetime since the last renew
  stale?: boolean; // it registered, but not within seen_within_seconds, and still holds leases
};
export type AdminPods = { pods: AdminPod[]; unheld: number; seen_within_seconds: number; moved_within_hours: number };

export const fetchPods = () => api.get<AdminPods>("/api/admin/fleet/pods");

export type PodSummary = {
  vehicles: number; // streamed in total
  running: number; // pods that registered recently and are not draining
  elsewhere: number; // of vehicles, held by pods that are not running (draining, stale or not registered)
  even: number; // the even split of all vehicles over running pods (ceil), 0 when none run
};

// isRunning: registered recently and not draining, the pods that take new vehicles.
export const isRunning = (x: AdminPod) => !!x.seen_at && !x.stale && !x.draining;

export function podSummary(p: AdminPods): PodSummary {
  const vehicles = p.pods.reduce((n, x) => n + x.vehicles, 0);
  const run = p.pods.filter(isRunning);
  const elsewhere = vehicles - run.reduce((n, x) => n + x.vehicles, 0);
  return { vehicles, running: run.length, elsewhere, even: run.length ? Math.ceil(vehicles / run.length) : 0 };
}

// summaryLine is the sentence above the pods: the total, where it runs, and what still sits on pods that are leaving.
export function summaryLine(s: PodSummary): string {
  const pods = (n: number) => `${n} running ${n === 1 ? "pod" : "pods"}`;
  const veh = (n: number) => `${n} ${n === 1 ? "vehicle" : "vehicles"}`;
  if (s.elsewhere === 0) return `${veh(s.vehicles)} on ${pods(s.running)}${s.running > 1 ? `, even split ${s.even} each` : ""}`;
  return `${veh(s.vehicles)}: ${s.vehicles - s.elsewhere} on ${pods(s.running)}, ${s.elsewhere} on draining, stale or unregistered pods${s.running > 1 ? `; even split ${s.even} each` : ""}`;
}

// podNotes are the short facts after a pod's counts: draining, not registered or stopped registering, recently
// taken, late renews.
export function podNotes(x: AdminPod, now: number = Date.now()): { text: string; tone: "info" | "warn" }[] {
  const out: { text: string; tone: "info" | "warn" }[] = [];
  if (x.draining) out.push({ text: "draining", tone: "info" });
  if (!x.seen_at) out.push({ text: "not registered", tone: "warn" });
  else if (x.stale) out.push({ text: `stopped registering, last seen ${agoFrom(x.seen_at, now)}`, tone: "warn" });
  if (x.moved_in > 0) out.push({ text: `${x.moved_in} taken in the last hour`, tone: "info" });
  if (x.late > 0) out.push({ text: `${x.late} ${x.late === 1 ? "lease" : "leases"} renewed late`, tone: "warn" });
  return out;
}

// The Pods tab's status line: the worst thing about streaming now, in words, and whether it points at Vehicles.
export type PodsLine = { tone: "ok" | "warn" | "bad"; text: string; detail: string; toVehicles: boolean };

const within = (h: number) => (h === 1 ? "the last hour" : `the last ${h} h`);

export function unheldLine(p: AdminPods): string {
  const n = p.unheld;
  if (n === 0) return `No vehicle lost its pod in ${within(p.moved_within_hours)}.`;
  return `${n} ${n === 1 ? "vehicle" : "vehicles"} lost ${n === 1 ? "its pod" : "their pod"} in ${within(p.moved_within_hours)} and ${n === 1 ? "is" : "are"} not streamed now.`;
}

export function podsLine(p: AdminPods, now: number = Date.now()): PodsLine {
  const s = podSummary(p);
  const look = p.pods.filter((x) => podTone(x, now) === "warn");
  if (p.unheld > 0) {
    return {
      tone: "bad",
      text: `${p.unheld} ${p.unheld === 1 ? "vehicle is" : "vehicles are"} not streamed`,
      detail: `${unheldLine(p)} If the count stays, check the pods below and the vehicles that are not streaming.`,
      toVehicles: true,
    };
  }
  if (s.vehicles > 0 && s.running === 0) {
    return { tone: "bad", text: "No running pod", detail: `${summaryLine(s)}. Every pod holding vehicles is draining, stale or not registered.`, toVehicles: false };
  }
  if (look.length > 0) {
    return {
      tone: "warn",
      text: `${look.length} ${look.length === 1 ? "pod needs" : "pods need"} a look`,
      detail: `${summaryLine(s)}. ${look.map((x) => `${x.pod}: ${podNotes(x, now).filter((n) => n.tone === "warn").map((n) => n.text).join(", ")}`).join("; ")}.`,
      toVehicles: false,
    };
  }
  if (p.pods.length === 0) return { tone: "warn", text: "No pod is streaming", detail: unheldLine(p), toVehicles: false };
  return { tone: "ok", text: "Streaming looks OK", detail: `${summaryLine(s)}. ${unheldLine(p)}`, toVehicles: false };
}

// podTone is a pod's row mark: LOOK when it is not registered, stopped registering, or renews late; draining is
// expected during a roll, so it is shown but not flagged.
export function podTone(x: AdminPod, now: number = Date.now()): "ok" | "warn" | "unknown" {
  if (podNotes(x, now).some((n) => n.tone === "warn")) return "warn";
  return x.draining ? "unknown" : "ok";
}
