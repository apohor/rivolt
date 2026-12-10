// One user's page opens like the rest of the admin site: a status line that says what is wrong with this account (or
// that nothing is) and the action that fits, then OK / LOOK / ACT rows. Pure, so the rules are unit-tested.
import type { AdminUserDetail, AdminUserRow } from "./api";
import { agoFrom } from "./adminFormat";
import { connection, lastData, noDataAlert, purge } from "./adminUsers";

export type UserTone = "ok" | "warn" | "bad" | "unknown";
// sync / refresh run here (Rivian actions, where this install allows them); enable points at the danger zone.
export type UserFix = "sync" | "refresh" | null;
export type UserLine = { tone: UserTone; text: string; detail?: string; fix: UserFix };
export type UserRow = { id: string; tone: UserTone; label: string; text: string };

const hours = (ms: number) => Math.floor(ms / 3_600_000);

export function userRows(u: AdminUserRow, d: AdminUserDetail | undefined, now: number): UserRow[] {
  const rows: UserRow[] = [];
  const c = connection(u);
  rows.push(
    c.state === "connected"
      ? { id: "rivian", tone: "ok", label: "Rivian", text: `connected${d?.rivian_session_at ? ` · session ${agoFrom(d.rivian_session_at, now)}` : ""}` }
      : c.state === "reauth"
        ? { id: "rivian", tone: "bad", label: "Rivian", text: `sign-in needed again${c.since ? ` since ${agoFrom(c.since, now)}` : ""}${d?.needs_reauth_reason ? ` · ${d.needs_reauth_reason}` : ""}` }
        : { id: "rivian", tone: "ok", label: "Rivian", text: "not connected" },
  );
  const data = lastData(u, now);
  const lease = u.leased === undefined ? "" : u.leased ? "leased to a pod" : "not leased";
  const last = data.kind === "at" ? `last data ${agoFrom(data.at, now)}` : data.kind === "none" ? "no data yet" : "";
  rows.push({
    id: "recording",
    tone: noDataAlert(u, now) ? "bad" : "ok",
    label: "Recording",
    text: [lease, last, `${u.vehicle_count} ${u.vehicle_count === 1 ? "vehicle" : "vehicles"}`].filter(Boolean).join(" · "),
  });
  rows.push({ id: "account", tone: u.disabled ? "warn" : "ok", label: "Account", text: [u.disabled ? "disabled: can't sign in" : "can sign in", u.role === "admin" ? "admin" : "", d ? `${d.active_sessions} live ${d.active_sessions === 1 ? "session" : "sessions"}` : "", u.last_seen_at ? `seen ${agoFrom(u.last_seen_at, now)}` : "never seen"].filter(Boolean).join(" · ") });
  const p = purge(u, now);
  rows.push(
    p.state === "pending"
      ? { id: "purge", tone: p.daysLeft <= 30 ? "warn" : "ok", label: "Purge", text: `${p.daysLeft === 0 ? "due now" : `in ${p.daysLeft} ${p.daysLeft === 1 ? "day" : "days"}`}${p.warned ? " · warning email sent" : ""}` }
      : { id: "purge", tone: "ok", label: "Purge", text: "not in scope" },
  );
  return rows;
}

// The worst thing about the account in words, and what fixes it here.
export function userLine(u: AdminUserRow, d: AdminUserDetail | undefined, now: number): UserLine {
  const c = connection(u);
  if (c.state === "reauth") {
    return { tone: "bad", text: "Rivian needs a new sign-in", detail: [c.since ? `Since ${agoFrom(c.since, now)}.` : "", d?.needs_reauth_reason ?? "", "Nothing records until they sign in again; Refresh session tries the stored one."].filter(Boolean).join(" "), fix: "refresh" };
  }
  if (noDataAlert(u, now)) {
    const data = lastData(u, now);
    const since = data.kind === "at" ? `for ${hours(data.ageMs)} h` : "yet";
    return { tone: "bad", text: `Leased to a pod, but no data ${since}`, detail: "Rivian is connected, so the recorder is not getting frames. Sync Rivian checks the account's vehicles now.", fix: "sync" };
  }
  if (u.disabled) return { tone: "warn", text: "This account is disabled", detail: "They can't sign in. Enable it in the danger zone below.", fix: null };
  const p = purge(u, now);
  if (p.state === "pending" && p.daysLeft <= 30) {
    return { tone: "warn", text: p.daysLeft === 0 ? "Due for the inactive-account purge" : `Purged in ${p.daysLeft} ${p.daysLeft === 1 ? "day" : "days"} unless Rivian is connected`, detail: p.warned ? "A warning email was sent." : undefined, fix: null };
  }
  if (c.state === "none") return { tone: "ok", text: "Signed up; Rivian not connected yet", fix: null };
  return { tone: "ok", text: "Everything looks OK for this account", fix: null };
}
