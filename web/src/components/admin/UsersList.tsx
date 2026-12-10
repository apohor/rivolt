import { useEffect, useRef, useState } from "react";
import { Link, useLocation, useSearchParams } from "react-router-dom";
import type { AdminUserCounts, AdminUserRow } from "../../lib/api";
import { connection, lastData, noDataAlert, purge, type UserFilter } from "../../lib/adminUsers";

// The admin Users list: one dense row per user with the things an operator scans for:
// is Rivian connected, when did data last arrive (red when a leased truck has gone quiet), when was
// the user last seen, and the inactive-account purge countdown. No buttons in the rows: a click opens the
// user's page, where the actions are (and the destructive ones sit apart, in a danger zone). The server searches, filters and pages (rows are the
// pages loaded so far, for the search and filter in the URL); the chip counts are the server's.

export const USER_CHIPS: { id: UserFilter; label: string }[] = [
  { id: "all", label: "All" },
  { id: "attention", label: "Needs attention" },
  { id: "reauth", label: "Re-auth" },
  { id: "nodata", label: "No data" },
  { id: "admins", label: "Admins" },
  { id: "disabled", label: "Disabled" },
  { id: "live", label: "Driving or charging" },
];

function ago(iso: string | null | undefined, now: number): string {
  if (!iso) return "never";
  const t = Date.parse(iso);
  if (!Number.isFinite(t)) return "—";
  const s = Math.max(0, Math.floor((now - t) / 1000));
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.floor(s / 60)}m ago`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`;
  return `${Math.floor(s / 86400)}d ago`;
}

export function UsersList({
  rows, counts, more, loading = false, onSelect, now = Date.now(),
}: {
  rows: AdminUserRow[];
  counts?: AdminUserCounts;
  more?: { loading: boolean; load: () => void } | null; // set when the server has another page
  loading?: boolean; // the search or filter changed and its first page is on the way
  onSelect: (id: string, from: string) => void;
  now?: number;
}) {
  // Search and filter live in the URL (?q= and ?f=), so opening a user and pressing Back, a reload or a
  // shared link all land on the same view of the list. They replace the history entry instead of adding one.
  const [params, setParams] = useSearchParams();
  const here = useLocation();

  const urlQ = params.get("q") ?? "";
  const f = params.get("f") as UserFilter | null;
  const filter: UserFilter = USER_CHIPS.some((c) => c.id === f) ? (f as UserFilter) : "all";
  // From the location as it is now, not the hook's last render: the search box writes ?q a moment after
  // typing, and a chip pressed in between must not be undone by a stale copy of ?f.
  const setParam = (key: "q" | "f", value: string) =>
    setParams(
      () => {
        const next = new URLSearchParams(window.location.search);
        if (value && !(key === "f" && value === "all")) next.set(key, value);
        else next.delete(key);
        return next;
      },
      { replace: true },
    );
  // The search box types into local state (a URL that lags a keystroke would swallow characters) and the
  // URL follows a moment later; a URL change that wasn't ours (Back, a link) replaces the text.
  const [q, setQ] = useState(urlQ);
  const written = useRef(urlQ);
  useEffect(() => {
    if (urlQ !== written.current) {
      written.current = urlQ;
      setQ(urlQ);
    }
  }, [urlQ]);
  useEffect(() => {
    if (q === written.current) return;
    const listPath = here.pathname;
    const t = window.setTimeout(() => {
      // A user opened within the wait: the link already carries the text, and writing the URL now (a navigation
      // relative to the list) would pull the page back to the list mid-transition.
      if (window.location.pathname !== listPath) return;
      written.current = q;
      setParam("q", q);
    }, 200);
    return () => window.clearTimeout(t);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [q]);
  const setFilter = (v: UserFilter) => setParam("f", v);
  // Where "All users" returns to from a user's page: this view, including text typed a moment ago.
  const fromParams = new URLSearchParams(params);
  if (q) fromParams.set("q", q);
  else fromParams.delete("q");
  const fromSearch = fromParams.toString();
  const from = `${here.pathname}${fromSearch ? `?${fromSearch}` : ""}`;
  const shown = rows;

  return (
    <div data-admin-users className="space-y-3">
      <div className="flex flex-wrap items-center gap-2">
        <input
          type="search"
          aria-label="Search users"
          placeholder="Search name or email"
          value={q}
          onChange={(e) => setQ(e.target.value)}
          className="input !w-full sm:!w-64"
        />
        <div role="group" aria-label="Filter users" className="flex flex-wrap gap-1.5">
          {USER_CHIPS.map((c) => (
            <button
              key={c.id}
              type="button"
              aria-pressed={filter === c.id}
              onClick={() => setFilter(c.id)}
              className={`rounded-full border px-2.5 py-1 text-xs ${
                filter === c.id ? "border-emerald-600 bg-emerald-950/50 text-emerald-200" : "border-neutral-700 text-neutral-300 hover:border-neutral-500"
              }`}
            >
              {c.label} {counts && <span className="tabular-nums text-neutral-400">{counts[c.id]}</span>}
            </button>
          ))}
        </div>
      </div>

      <div className="@container rounded-md border border-neutral-800" data-users-list>
        <div
          data-users-head
          aria-hidden
          className={`hidden border-b border-neutral-800 px-3 py-2 text-xs text-neutral-400 @3xl:grid @3xl:gap-x-3 ${COLS}`}
        >
          <span>User</span>
          <span>Rivian</span>
          <span>Last data</span>
          <span>Last seen</span>
          <span>Purge</span>
        </div>
        <ul className="divide-y divide-neutral-800">
          {shown.map((u) => (
            <li
              key={u.id}
              data-user-row={u.id}
              onClick={opensUser(onSelect, u.id, from)}
              className={`grid cursor-pointer grid-cols-2 gap-x-4 gap-y-3 px-3 py-3 hover:bg-neutral-900/50 @3xl:items-start @3xl:gap-x-3 ${COLS}`}
            >
              <div className="col-span-2 min-w-0 @3xl:col-span-1"><UserBlock u={u} from={from} /></div>
              <Cell label="Rivian"><RivianCell u={u} now={now} /></Cell>
              <Cell label="Last data"><LastDataCell u={u} now={now} /></Cell>
              <Cell label="Last seen"><span className="tabular-nums text-neutral-300" title={u.last_seen_at ?? ""}>{ago(u.last_seen_at, now)}</span></Cell>
              <Cell label="Purge"><PurgeCell u={u} now={now} /></Cell>
            </li>
          ))}
          {shown.length === 0 && !loading && <li className="px-3 py-6 text-center text-sm text-neutral-400">No users match.</li>}
        </ul>
      </div>
      {loading && <p role="status" className="text-xs text-neutral-400">Loading…</p>}
      {more && (
        <button
          type="button"
          disabled={more.loading}
          onClick={more.load}
          className="rounded-md border border-neutral-700 px-3 py-1.5 text-sm text-neutral-200 hover:border-neutral-500 disabled:opacity-50"
        >
          {more.loading ? "Loading…" : "Show more"}
        </button>
      )}

    </div>
  );
}

// A click anywhere on a user's row or card opens them, except on the row's own controls (the actions,
// the name link): those keep their own meaning.
const opensUser = (onSelect: (id: string, from: string) => void, id: string, from: string) => (e: React.MouseEvent) => {
  if ((e.target as HTMLElement).closest("button, a, input, select, textarea, label, summary")) return;
  onSelect(id, from);
};

// One tree for every width: a row is a grid. At phone width (the list's container under 48 rem) it
// stacks as a card (name, then the status cells two across); wider, the cells line up
// under the header. Container queries, not the viewport, so it also fits a narrow column.
const COLS = "@3xl:grid-cols-[minmax(0,2.4fr)_minmax(0,1fr)_minmax(0,1.1fr)_minmax(0,.8fr)_minmax(0,.8fr)]";

// A status cell. Its label shows when the row is stacked; wide, the header above names the column and
// the label stays for screen readers.
function Cell({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="min-w-0 text-sm">
      <div className="text-xs text-neutral-400 @3xl:sr-only">{label}</div>
      {children}
    </div>
  );
}

function UserBlock({ u, from }: { u: AdminUserRow; from: string }) {
  const name = u.display_name || u.username;
  return (
    <>
      <Link to={`/admin/users/${u.id}`} state={{ from }} aria-label={`Open ${name}`} className="font-medium text-neutral-100 hover:underline">
        {name}
      </Link>
      <div className="break-all text-xs text-neutral-400">{u.email || u.username}</div>
      <div className="mt-0.5 text-xs text-neutral-400">
        <span data-col="vehicles">{u.vehicle_count} {u.vehicle_count === 1 ? "vehicle" : "vehicles"}</span>
        {" · "}
        <span data-col="receipts">Receipts {u.receipts_opt_in === undefined ? "—" : u.receipts_opt_in ? "on" : "off"}</span>
        {" · "}
        <span data-col="joined">Joined {new Date(u.created_at).toLocaleDateString()}</span>
      </div>
      <div className="mt-0.5 flex gap-1">
        {u.role === "admin" && <span className="rounded-full border border-emerald-700 px-1.5 text-[11px] text-emerald-300">admin</span>}
        {u.disabled && <span className="rounded-full border border-amber-700 px-1.5 text-[11px] text-amber-300">disabled</span>}
        {u.driving && <span data-now="driving" className="rounded-full border border-sky-800 px-1.5 text-[11px] text-sky-300">driving now</span>}
        {u.charging && <span data-now="charging" className="rounded-full border border-sky-800 px-1.5 text-[11px] text-sky-300">charging now</span>}
      </div>
    </>
  );
}

function RivianCell({ u, now }: { u: AdminUserRow; now: number }) {
  const conn = connection(u);
  return (
    <span data-col="rivian" className="block">
      {conn.state === "connected" && <span className="text-emerald-300">Connected</span>}
      {conn.state === "none" && <span className="text-neutral-400">Not connected</span>}
      {conn.state === "reauth" && (
        <span className="text-rose-300">
          Needs re-auth
          <span className="block text-xs text-neutral-400">since {ago(conn.since, now)}</span>
        </span>
      )}
    </span>
  );
}

function LastDataCell({ u, now }: { u: AdminUserRow; now: number }) {
  const data = lastData(u, now);
  const quiet = noDataAlert(u, now);
  return (
    <span data-col="last-data" className="block tabular-nums" title={data.kind === "at" ? data.at : undefined}>
      {data.kind === "unknown" && <span className="text-neutral-500">—</span>}
      {data.kind === "none" && <span className="text-neutral-400">none</span>}
      {data.kind === "at" && <span className={quiet ? "text-rose-300" : "text-neutral-200"}>{ago(data.at, now)}</span>}
      {quiet && (
        <span data-no-data-alert className="mt-0.5 block w-fit rounded-full border border-rose-700 bg-rose-950/50 px-2 py-0.5 text-[11px] font-medium text-rose-200">
          Leased, no data 2h+
        </span>
      )}
    </span>
  );
}

function PurgeCell({ u, now }: { u: AdminUserRow; now: number }) {
  const pg = purge(u, now);
  return (
    <span data-col="purge" className="block">
      {pg.state === "pending" ? (
        <span className={pg.daysLeft <= 30 ? "text-amber-300" : "text-neutral-300"}>
          {pg.daysLeft === 0 ? "Purge due" : `Purge in ${pg.daysLeft}d`}
          {pg.warned && <span className="block text-xs text-neutral-400">warned</span>}
        </span>
      ) : (
        <span className="text-neutral-500">—</span>
      )}
    </span>
  );
}
