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
};
export type AdminPods = { pods: AdminPod[]; unheld: number; seen_within_seconds: number; moved_within_hours: number };

export const fetchPods = () => api.get<AdminPods>("/api/admin/fleet/pods");

export type PodSummary = {
  vehicles: number; // streamed in total
  running: number; // pods that registered recently and are not draining
  even: number; // the even split over running pods (ceil), 0 when none run
};

export function podSummary(p: AdminPods): PodSummary {
  const vehicles = p.pods.reduce((n, x) => n + x.vehicles, 0);
  const running = p.pods.filter((x) => x.seen_at && !x.draining).length;
  return { vehicles, running, even: running ? Math.ceil(vehicles / running) : 0 };
}

// podNotes are the short facts after a pod's counts: draining, not registered, recently taken, late renews.
export function podNotes(x: AdminPod): { text: string; tone: "info" | "warn" }[] {
  const out: { text: string; tone: "info" | "warn" }[] = [];
  if (x.draining) out.push({ text: "draining", tone: "info" });
  if (!x.seen_at) out.push({ text: "not registered", tone: "warn" });
  if (x.moved_in > 0) out.push({ text: `${x.moved_in} taken in the last hour`, tone: "info" });
  if (x.late > 0) out.push({ text: `${x.late} ${x.late === 1 ? "lease" : "leases"} renewed late`, tone: "warn" });
  return out;
}
