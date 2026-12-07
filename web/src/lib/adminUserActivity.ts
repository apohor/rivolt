import { api } from "./api";
import { actionLabel } from "./adminAudit";

// The admin user page's Timeline, Sessions and Errors (GET /api/admin/users/{id}/timeline, /sessions, /errors;
// POST .../sessions/{sid}/revoke). Kept out of api.ts so none of it ships in the driver bundle.

export type TimelineKind = "signup" | "reauth_needed" | "sign_in" | "vehicle_added" | "drive" | "charge" | "import" | "admin";
export type TimelineItem = { at: string; key: string; kind: TimelineKind; detail?: Record<string, unknown> };
export type TimelinePage = { items: TimelineItem[]; next_before: string | null };

export type AdminSession = { id: string; client: string; device?: string; created_at: string; last_seen_at: string; expires_at: string };
export type AdminSessions = { items: AdminSession[]; can_revoke: boolean };

export type AdminUserErrors = {
  reauth: { needed: boolean; reason?: string; at?: string };
  failed_imports: { id: string; at: string; source: string; error: string; undone: boolean }[];
  receipts?: { last_attempt_at: string; last_success_at?: string; last_error?: string };
};

// sessionLabel names a session the same way in its row and in the revoke confirm.
export function sessionLabel(s: Pick<AdminSession, "device" | "client">): string {
  return s.device || (s.client === "app" ? "App" : "Web browser");
}

const u = (id: string) => `/api/admin/users/${encodeURIComponent(id)}`;

export const userActivity = {
  // next_before is passed back unchanged: a UTC time~kind~key string.
  timeline: (id: string, before?: string) => api.get<TimelinePage>(`${u(id)}/timeline?limit=50${before ? `&before=${encodeURIComponent(before)}` : ""}`),
  sessions: (id: string) => api.get<AdminSessions>(`${u(id)}/sessions`),
  revoke: (id: string, sid: string) => api.post<{ revoked: true }>(`${u(id)}/sessions/${encodeURIComponent(sid)}/revoke`),
  errors: (id: string) => api.get<AdminUserErrors>(`${u(id)}/errors`),
};

const num = (v: unknown): number | null => (typeof v === "number" && Number.isFinite(v) ? v : null);
const str = (v: unknown): string => (typeof v === "string" ? v : "");
const count = (v: unknown, one: string, many: string): string => {
  const n = num(v) ?? 0;
  return `${n} ${n === 1 ? one : many}`;
};
const mins = (v: unknown): string => {
  const m = num(v);
  if (m === null) return "in progress";
  return m < 60 ? `${m} min` : `${Math.floor(m / 60)} h ${m % 60} min`;
};

// timelineText is one entry as a line: what happened, with the counts and states the server sends (never a place,
// a VIN or an amount of money: the API carries none).
export function timelineText(it: TimelineItem): string {
  const d = it.detail ?? {};
  switch (it.kind) {
    case "signup":
      return "Signed up";
    case "reauth_needed":
      return "Rivian sign-in needed again";
    case "sign_in":
      return `Signed in on the ${str(d.client) === "app" ? "app" : "web"}${d.revoked ? " (session since revoked)" : ""}`;
    case "vehicle_added":
      return `Vehicle added${str(d.model) ? `: ${str(d.model)}` : ""}`;
    case "drive":
      return `Drive · ${mins(d.minutes)}`;
    case "charge": {
      const kwh = num(d.kwh);
      const parts = [`Charge · ${mins(d.minutes)}`];
      if (kwh !== null && kwh > 0) parts.push(`${kwh} kWh`);
      if (str(d.state)) parts.push(str(d.state).replace(/_/g, " "));
      return parts.join(" · ");
    }
    case "import": {
      const state = d.failed ? "failed" : d.undone ? "undone" : d.finished ? `${count(d.drives, "drive", "drives")}, ${count(d.charges, "charge", "charges")}` : "running";
      return `Import from ${str(d.source) || "a file"} · ${state}`;
    }
    case "admin":
      return `Admin: ${actionLabel(str(d.action))}${str(d.outcome) && str(d.outcome) !== "ok" ? ` (${str(d.outcome)})` : ""}`;
    default:
      return it.kind;
  }
}

// timelineTone marks the entries an admin looks for first.
export function timelineTone(it: TimelineItem): "bad" | "admin" | "plain" {
  if (it.kind === "reauth_needed" || (it.kind === "import" && it.detail?.failed)) return "bad";
  if (it.kind === "admin") return "admin";
  return "plain";
}

// errorCount is how many problems the Errors card shows (the reauth gate, each failed import not undone, a failing
// receipts sync).
export function errorCount(e: AdminUserErrors): number {
  return (e.reauth.needed ? 1 : 0) + e.failed_imports.filter((f) => !f.undone).length + (e.receipts?.last_error ? 1 : 0);
}
