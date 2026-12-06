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
export type DRBadge = { tone: "ok" | "bad" | "unknown"; text: string; problem?: string; note?: string };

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

// The Worker marks a site report STALE after 120 s (cloudflare/dr-status STALE_MS); `at` is when it built this body. A body older than that
// (a cached copy, a stuck edge) or with no readable `at` can't say ok, so it reads as unavailable. Attention stays attention at any age.
export const DR_STALE_MS = 120_000;
// Long enough for a slow Access round trip, well under the 30 s poll, so one hung request never stacks up behind the next.
export const DR_TIMEOUT_MS = 10_000;

const READY: Record<NonNullable<DRStatus["ready"]>, string> = { take: "take to cloud ready", back: "back to lab ready", promote: "promote ready" };

export function drBadge(s: DRStatus | null, now = Date.now()): DRBadge {
  if (!s) return { tone: "unknown", text: "Failover status unavailable" };
  if (s.status === "attention") return { tone: "bad", text: "Failover: needs attention", problem: s.problems[0] };
  const at = Date.parse(s.at);
  if (!Number.isFinite(at)) return { tone: "unknown", text: "Failover status unavailable", problem: "the status has no time" };
  const age = Math.round((now - at) / 1000);
  if (now - at > DR_STALE_MS) return { tone: "unknown", text: "Failover status unavailable", problem: `the status is ${age} s old` };
  if (at - now > DR_STALE_MS) return { tone: "unknown", text: "Failover status unavailable", problem: "the status is dated in the future" };
  const writer = s.writer ? `${s.writer} writes` : "no writer";
  const lease = s.lease_holder ? `lease ${s.lease_holder}${s.lease_epoch != null ? ` (epoch ${s.lease_epoch})` : ""}` : "no lease holder";
  // `ready` names the switch whose checks all pass: information, never an alert (in normal running it is "take").
  return { tone: "ok", text: `Failover: ok, ${writer}, ${lease}`, ...(s.ready ? { note: READY[s.ready] } : {}) };
}

// Same-origin GET, so the browser's Access cookie goes with it. A redirect (Access sign-in), an error
// status, a body that isn't JSON or no answer within DR_TIMEOUT_MS all read as unavailable.
export async function fetchDRStatus(signal?: AbortSignal, opts: { url?: string; timeoutMs?: number } = {}): Promise<DRStatus | null> {
  const ctl = new AbortController();
  const stop = () => ctl.abort();
  if (signal?.aborted) return null;
  signal?.addEventListener("abort", stop, { once: true });
  const timer = setTimeout(stop, opts.timeoutMs ?? DR_TIMEOUT_MS);
  try {
    const res = await fetch(opts.url ?? "/dr/status.json", { credentials: "same-origin", redirect: "error", cache: "no-store", headers: { Accept: "application/json" }, signal: ctl.signal });
    if (!res.ok) return null;
    return parseDRStatus(await res.json());
  } catch {
    return null;
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener("abort", stop);
  }
}
