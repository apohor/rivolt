// The failover status the /dr edge page publishes (same origin, behind the same Access policy) at
// /dr/status.json, read by the admin Home badge. Read-only: the admin site never acts on failover.
export type DRSite = "lab" | "cloud";
export type DRStatus = {
  status: "ok" | "attention";
  lease_holder: DRSite | null;
  lease_epoch: number | null;
  writer: DRSite | null;
  problems: string[];
  at: string;
  ready: "take" | "back" | "promote" | null;
};

// What the badge shows: its tone, one line, and the first problem when there is one.
export type DRBadge = { tone: "ok" | "bad" | "unknown"; text: string; problem?: string };

const site = (s: unknown): s is DRSite => s === "lab" || s === "cloud";

// A body that isn't the expected shape reads as unavailable, never as ok.
export function parseDRStatus(body: unknown): DRStatus | null {
  if (!body || typeof body !== "object") return null;
  const b = body as Record<string, unknown>;
  if (b.status !== "ok" && b.status !== "attention") return null;
  return {
    status: b.status,
    lease_holder: site(b.lease_holder) ? b.lease_holder : null,
    lease_epoch: typeof b.lease_epoch === "number" ? b.lease_epoch : null,
    writer: site(b.writer) ? b.writer : null,
    problems: Array.isArray(b.problems) ? b.problems.filter((p): p is string => typeof p === "string") : [],
    at: typeof b.at === "string" ? b.at : "",
    ready: b.ready === "take" || b.ready === "back" || b.ready === "promote" ? b.ready : null,
  };
}

export function drBadge(s: DRStatus | null): DRBadge {
  if (!s) return { tone: "unknown", text: "Failover status unavailable" };
  if (s.status === "attention") return { tone: "bad", text: "Failover: needs attention", problem: s.problems[0] };
  const writer = s.writer ? `${s.writer} writes` : "no writer";
  const lease = s.lease_holder ? `lease ${s.lease_holder}${s.lease_epoch != null ? ` (epoch ${s.lease_epoch})` : ""}` : "no lease holder";
  return { tone: "ok", text: `Failover: ok, ${writer}, ${lease}` };
}

// Same-origin GET, so the browser's Access cookie goes with it. A redirect (Access sign-in), an error
// status or a body that isn't JSON all read as unavailable.
export async function fetchDRStatus(signal?: AbortSignal): Promise<DRStatus | null> {
  try {
    const res = await fetch("/dr/status.json", { credentials: "same-origin", redirect: "error", headers: { Accept: "application/json" }, signal });
    if (!res.ok) return null;
    return parseDRStatus(await res.json());
  } catch {
    return null;
  }
}
