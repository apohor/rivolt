import { useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type AdminAuditRow } from "../lib/api";
import { agoFrom } from "../lib/adminFormat";
import { AUDIT_ACTIONS, actionLabel, detailPairs, outcome } from "../lib/adminAudit";
import { displayName, MAX_USERS_PAGE, useUserSearch, useUsersByIds } from "../lib/adminUsersQuery";
import { Spinner } from "./ui";
import { Section, StatusLine, type AdminTone } from "./admin/kit";
import { adminApi } from "../lib/adminApi";

// Admin > Audit (new look): every admin write, newest first, read-only. Filter by action, by who
// did it, or by the user it was about; "Load older" follows the server's cursor.
const PAGE = 50;
const errText = (e: unknown) => (e instanceof Error ? e.message : String(e ?? "unknown error"));

// Names for the users the rows on screen mention, looked up by id (never the whole user list).
export function useNames(rows: AdminAuditRow[], extra: string[] = []) {
  const { byId } = useUsersByIds([...rows.flatMap((r) => [r.actor_user_id, r.target_user_id]), ...extra]);
  const name = (id?: string | null) => {
    if (!id) return null;
    const u = byId.get(id);
    return u ? displayName(u) : id.slice(0, 8);
  };
  return name;
}

export function AuditNext() {
  const [action, setAction] = useState("");
  const [actor, setActor] = useState("");
  const [target, setTarget] = useState("");
  const [find, setFind] = useState("");
  // "Done by": every admin up to the server's page cap (a handful in practice).
  const admins = useUserSearch("", "admins", true, MAX_USERS_PAGE);
  const found = useUserSearch(find);
  const q = useInfiniteQuery({
    queryKey: ["admin", "audit", "page", action, actor, target],
    queryFn: ({ pageParam }) => adminApi.adminAudit({ action, actor, target_user: target, limit: PAGE, before: pageParam }),
    initialPageParam: undefined as number | undefined,
    getNextPageParam: (last) => last.next_before ?? undefined,
    retry: 0,
  });
  // A failed first page or reload keeps the last read in the cache: none of it is shown as current, and no Load older is
  // offered off it (its cursor would bring the last read back). A failed older page keeps the rows already loaded.
  const stale = q.isError && !q.isFetchNextPageError;
  const rows = useMemo(() => (stale ? [] : (q.data?.pages.flatMap((p) => p.items) ?? [])), [q.data, stale]);
  const name = useNames(rows, [actor, target]);
  // The "About user" choices: users matching the search box, plus the one chosen.
  const targetOptions = (found.data?.users ?? []).map((u) => ({ id: u.id, label: displayName(u) }));
  if (target && !targetOptions.some((o) => o.id === target)) targetOptions.unshift({ id: target, label: name(target) ?? target });
  const filtered = action !== "" || actor !== "" || target !== "";
  const failed = rows.filter((r) => outcome(r).tone === "bad").length;
  const latest = rows[0];
  const line: { tone: AdminTone; text: string; detail?: string } = stale
    ? { tone: "unknown", text: q.data ? "Couldn't refresh the audit log" : "Couldn't load the audit log", detail: `${errText(q.error)}. Nothing from the last read is shown.` }
    : !q.data
      ? { tone: "unknown", text: "Loading the audit log…" }
      : failed > 0
        ? { tone: "warn", text: `${failed} ${failed === 1 ? "action" : "actions"} in this list failed or ${failed === 1 ? "was" : "were"} refused`, detail: "See the Result column." }
        : latest
          ? { tone: "act", text: `Last ${filtered ? "matching " : ""}action ${agoFrom(latest.at)}: ${actionLabel(latest.action)}`, detail: `By ${name(latest.actor_user_id) ?? "an unknown admin"}. Every admin change is recorded with who, when and the result; a settings change can be reverted from its row.` }
          : { tone: "act", text: filtered ? "No entries match these filters" : "No admin actions recorded yet" };

  return (
    <div data-admin-audit className="min-w-0 space-y-5">
      <StatusLine tone={line.tone} text={line.text} detail={line.detail}>
        {filtered && (
          <button type="button" onClick={() => { setAction(""); setActor(""); setTarget(""); }} className="adm-btn">
            Clear filters
          </button>
        )}
      </StatusLine>
      <Section title="Audit log" id="audit-log">
        <div className="space-y-3">
          <div className="flex flex-wrap items-end gap-3">
            <Select label="Action" value={action} onChange={setAction} options={[{ id: "", label: "All actions" }, ...AUDIT_ACTIONS.map((a) => ({ id: a.id, label: a.label }))]} />
            <Select label="Done by" value={actor} onChange={setActor} options={[{ id: "", label: "Anyone" }, ...(admins.data?.users ?? []).map((u) => ({ id: u.id, label: displayName(u) }))]} />
            <label className="flex flex-col gap-1 text-xs font-medium text-[var(--adm-dim)]">
              Find user
              <input type="search" value={find} onChange={(e) => setFind(e.target.value)} placeholder="Name or email" className="input !w-44" />
            </label>
            <Select label="About user" value={target} onChange={setTarget} options={[{ id: "", label: "Any user" }, ...targetOptions]} />
          </div>

          {q.isLoading && <Spinner />}
          {q.data && !stale && rows.length === 0 && <p className="text-sm text-[var(--adm-dim)]">{filtered ? "No entries match these filters." : "No admin actions recorded yet."}</p>}
          {rows.length > 0 && <AuditTable rows={rows} name={name} />}
          {q.hasNextPage && !stale && (
            <button type="button" disabled={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()} className="adm-btn">
              {q.isFetchingNextPage ? "Loading…" : "Load older"}
            </button>
          )}
          {/* Said by its button, so it is in view where it was pressed (not above 50 rows). */}
          {q.isFetchNextPageError && (
            <p role="alert" data-load-failed className="text-sm adm-tone-bad">
              Couldn't load older entries: {errText(q.error)}
            </p>
          )}
          {q.data && !stale && !q.hasNextPage && rows.length > 0 && <p className="text-xs text-[var(--adm-label)]">That is everything: {rows.length} entr{rows.length === 1 ? "y" : "ies"}.</p>}
        </div>
      </Section>
    </div>
  );
}

function Select({ label, value, onChange, options }: { label: string; value: string; onChange: (v: string) => void; options: { id: string; label: string }[] }) {
  return (
    <label className="flex flex-col gap-1 text-xs font-medium text-[var(--adm-dim)]">
      {label}
      <select value={value} onChange={(e) => onChange(e.target.value)} className="input !w-auto min-w-[10rem]">
        {options.map((o) => (
          <option key={o.id} value={o.id}>{o.label}</option>
        ))}
      </select>
    </label>
  );
}

export function AuditTable({ rows, name, compact = false }: { rows: AdminAuditRow[]; name: (id?: string | null) => string | null; compact?: boolean }) {
  return (
    <div tabIndex={0} role="region" aria-label="Admin history entries" className="adm-card overflow-x-auto !p-0">
      <table className={`w-full text-sm ${compact ? "min-w-[460px]" : "min-w-[760px]"}`}>
        <thead className="text-left text-xs text-[var(--adm-dim)]">
          <tr>
            <th scope="col" className="px-3 py-2">When</th>
            {!compact && <th scope="col" className="px-3 py-2">Done by</th>}
            <th scope="col" className="px-3 py-2">Action</th>
            {!compact && <th scope="col" className="px-3 py-2">About</th>}
            <th scope="col" className="px-3 py-2">Result</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => <AuditRow key={r.id} r={r} name={name} compact={compact} />)}
        </tbody>
      </table>
    </div>
  );
}

function AuditRow({ r, name, compact }: { r: AdminAuditRow; name: (id?: string | null) => string | null; compact: boolean }) {
  const o = outcome(r);
  const pairs = detailPairs(r.details);
  const about = name(r.target_user_id) ?? (r.target_id ? `${r.target_type}: ${r.target_id}` : r.target_type);
  return (
    <tr data-audit-row={r.id} className="border-t border-[var(--adm-line)] align-top">
      <td className="px-3 py-2 text-xs tabular-nums text-[var(--adm-text)]" title={new Date(r.at).toLocaleString()}>{agoFrom(r.at)}</td>
      {!compact && (
        <td className="px-3 py-2">
          <div className="text-[var(--adm-ink)]">{name(r.actor_user_id)}</div>
          <div className="text-xs text-[var(--adm-dim)]">{r.access_email ? `${r.access_email} · ` : ""}{r.ip}</div>
        </td>
      )}
      <td className="px-3 py-2">
        <div className="text-[var(--adm-ink)]">
          {actionLabel(r.action)}
          {r.revertible && (
            <Link to={`/admin/settings?revert=${r.id}`} aria-label={`Revert this change to ${r.target_id}`} className="ml-2 text-xs text-[var(--adm-act)] underline underline-offset-2">
              Revert…
            </Link>
          )}
        </div>
        {pairs.length > 0 && (
          <details className="text-xs text-[var(--adm-dim)]">
            <summary className="cursor-pointer text-[var(--adm-text)]">Details</summary>
            <ul className="mt-1 space-y-0.5 font-mono">
              {pairs.map((p) => <li key={p} className="break-all">{p}</li>)}
            </ul>
          </details>
        )}
      </td>
      {!compact && <td className="px-3 py-2 text-[var(--adm-text)]">{about}</td>}
      <td className="px-3 py-2">
        <span className={o.tone === "ok" ? "adm-tone-ok" : o.tone === "bad" ? "adm-tone-bad" : "adm-tone-warn"}>{o.label}</span>
      </td>
    </tr>
  );
}

// The per-user history on the user detail: the last few actions taken about this user.
export function UserAuditHistory({ userID, bare = false }: { userID: string; bare?: boolean }) {
  const q = useQuery({ queryKey: ["admin", "audit", "user", userID], queryFn: () => adminApi.adminAudit({ target_user: userID, limit: 10 }), retry: 0 });
  const name = useNames(q.data?.items ?? []);
  if (q.isLoading) return <Spinner />;
  const rows = q.data?.items ?? [];
  if (q.isError)
    return (
      <p role="alert" data-user-audit-failed className="text-sm adm-tone-bad">
        Couldn't read this user's admin history: {errText(q.error)}
      </p>
    );
  return (
    <section aria-label="Admin history" data-user-audit className="space-y-2">
      {!bare && <h3 className="text-xs font-semibold uppercase tracking-wide text-[var(--adm-dim)]">Admin history</h3>}
      {rows.length === 0 ? <p className="text-sm text-[var(--adm-dim)]">Nothing recorded about this user.</p> : <AuditTable rows={rows} name={name} compact />}
    </section>
  );
}
