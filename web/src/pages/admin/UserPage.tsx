import { useState } from "react";
import { Link, useLocation, useNavigate, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { type AdminUserDetail, type AdminUserRow } from "../../lib/api";
import { agoFrom } from "../../lib/adminFormat";
import { connection, lastData, noDataAlert, purge } from "../../lib/adminUsers";
import { grafanaUserExploreURL } from "../../lib/adminGrafana";
import { useUserCounts, useUsersByIds } from "../../lib/adminUsersQuery";
import { useImpersonationDisabled, useRivianActions } from "../../lib/config";
import { startImpersonation } from "../../lib/impersonation";
import { Card, ErrorBox, Spinner } from "../../components/ui";
import { TypedConfirmDialog } from "../../components/TypedConfirmDialog";
import { ResetAccess } from "../../components/admin/ResetAccess";
import { UserAuditHistory } from "../../components/AdminAuditNext";
import { useUserActions } from "../../components/admin/useUserActions";
import { UserErrorsCard, UserSessionsCard, UserTimelineCard } from "../../components/admin/UserActivity";
import { adminApi } from "../../lib/adminApi";
import { userLine, userRows, type UserFix } from "../../lib/adminUserStatus";
import { AdminButton, HealthRows, Section, StatusLine } from "../../components/admin/kit";

// /admin/users/:id: one user, as a page in the /dr shape. A status line with what is wrong with the account and the
// action that fits, health rows, what is failing, live sessions and the timeline; identity, activity, vehicles, signup
// origin and admin history in one Details block; then the other actions and a danger zone. The list is the page before
// this one, so the browser's back button returns to it.
export default function UserPage({ currentUserID }: { currentUserID: string }) {
  const { id = "" } = useParams();
  // Opened from the list, "All users" returns to the same view of it (its search and filter).
  const from = (useLocation().state as { from?: string } | null)?.from;
  const back = from?.startsWith("/admin/users") ? from : "/admin/users";
  // This user's list row (status), and the count of active admins (the last one can't be demoted).
  const list = useUsersByIds([id]);
  const counts = useUserCounts();
  const detail = useQuery({ queryKey: ["admin", "user", id], queryFn: () => adminApi.adminUserDetail(id), enabled: !!id, retry: 0 });
  const row = list.byId.get(id);

  return (
    <div data-user-page={id} className="space-y-4">
      <Link to={back} className="inline-block text-sm text-emerald-300 underline-offset-2 hover:underline">
        ← All users
      </Link>
      {list.isLoading && <Spinner />}
      {list.isError && !row && <ErrorBox title="Failed to load the user" detail={String((list.error as Error).message)} />}
      {!list.isLoading && !list.isError && !row && (
        <Card title="User not found">
          <p className="text-sm text-neutral-400">There is no user with this id. They may have been deleted.</p>
        </Card>
      )}
      {row && (
        <UserBody
          back={back}
          row={row}
          // A failed refetch keeps the last row in the cache: the page must not read it as the account's state now.
          readError={list.isError ? String((list.error as Error).message) : null}
          d={detail.data}
          detailError={detail.isError ? String((detail.error as Error).message) : null}
          adminCount={counts.data?.active_admins ?? 0}
          currentUserID={currentUserID}
        />
      )}
    </div>
  );
}

// Where the last action was started, so its result (or failure) shows next to that button, not off-screen.
export type NoteAt = "line" | "other" | "danger";

function UserBody({ back, row, readError, d, detailError, adminCount, currentUserID }: { back: string; row: AdminUserRow; readError: string | null; d: AdminUserDetail | undefined; detailError: string | null; adminCount: number; currentUserID: string }) {
  const now = Date.now();
  const name = row.display_name || row.username;
  const conn = connection(row);
  const data = lastData(row, now);
  const quiet = noDataAlert(row, now);
  const pg = purge(row, now);
  const acts = useUserActions();
  const rivianActions = useRivianActions();
  const impersonationDisabled = useImpersonationDisabled();
  const [noteAt, setNoteAt] = useState<NoteAt>("line");
  const line = readError
    ? { tone: "unknown" as const, text: "Can't read this account", detail: `${readError}. What follows is from the last read and may be out of date.`, fix: null }
    : userLine(row, d, now);
  const busy = acts.busyID === row.id;
  const viewAs = row.role !== "admin" && !impersonationDisabled;
  return (
    <>
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <h1 className="break-words text-2xl font-semibold tracking-tight text-[var(--adm-ink)]">{name}</h1>
          <p className="break-all text-sm text-[var(--adm-dim)]">
            {row.email || row.username} · {row.role} · joined {new Date(row.created_at).toLocaleDateString()}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2 text-xs">
          {row.disabled && <span className="adm-chip adm-tone-warn">disabled</span>}
          {conn.state === "reauth" && <span className="adm-chip adm-tone-bad">needs re-auth</span>}
        </div>
      </header>
      {detailError && <ErrorBox title="Couldn't load the details" detail={detailError} />}

      <StatusLine tone={line.tone} text={line.text} detail={line.detail}>
        {line.fix === "sync" && rivianActions && <AdminButton kind="main" disabled={busy} onClick={() => { setNoteAt("line"); void acts.sync(row); }}>Sync Rivian</AdminButton>}
        {line.fix === "refresh" && rivianActions && <AdminButton kind="main" disabled={busy} onClick={() => { setNoteAt("line"); void acts.refreshSession(row); }}>Refresh session</AdminButton>}
        {viewAs && (
          <AdminButton onClick={() => { startImpersonation({ id: row.id, email: row.email || row.username }); window.location.assign("/"); }}>
            View as {name}
          </AdminButton>
        )}
      </StatusLine>
      {acts.note && noteAt === "line" && <ActionNote text={acts.note} />}

      {!readError && (
        <Section title="Health" id="user-health">
          <HealthRows label="This account's health" rows={userRows(row, d, now)} />
        </Section>
      )}

      <div className="grid gap-4 lg:grid-cols-2 [&>*]:min-w-0">
        <UserErrorsCard userID={row.id} />
        <UserSessionsCard userID={row.id} name={name} />
      </div>

      <UserTimelineCard userID={row.id} />

      <details data-user-details className="adm-card p-4">
        <summary className="cursor-pointer text-sm font-medium text-[var(--adm-ink)]">Details: identity, activity, vehicles, signup origin, admin history</summary>
        <div className="mt-4 space-y-4">
      <div className="grid gap-4 lg:grid-cols-2 [&>*]:min-w-0">
        <Card title="Identity">
          <Facts>
            <Fact label="User ID"><code className="break-all text-xs">{row.id}</code></Fact>
            <Fact label="Joined">{new Date(row.created_at).toLocaleString()}</Fact>
            <Fact label="Last seen">{row.last_seen_at ? `${agoFrom(row.last_seen_at)} (${new Date(row.last_seen_at).toLocaleString()})` : "never"}</Fact>
            <Fact label="Active sessions">{d ? d.active_sessions : "…"}</Fact>
            <Fact label="Onboarding">{d ? (d.onboarding_completed ? "Completed" : "Pending") : "…"}</Fact>
            <Fact label="Monthly receipts">{row.receipts_opt_in === undefined ? "—" : row.receipts_opt_in ? "On" : "Off"}</Fact>
          </Facts>
        </Card>

        <Card title="Rivian">
          <Facts>
            <Fact label="Connection">
              {conn.state === "connected" && <span className="text-emerald-300">Connected{d?.rivian_session_at ? ` · session ${agoFrom(d.rivian_session_at)}` : ""}</span>}
              {conn.state === "none" && <span className="text-neutral-400">Not connected</span>}
              {conn.state === "reauth" && (
                <span className="text-rose-300">
                  Needs re-auth{conn.since ? `, since ${agoFrom(conn.since)}` : ""}
                  {d?.needs_reauth_reason && <span className="block text-xs text-neutral-400">{d.needs_reauth_reason}</span>}
                </span>
              )}
            </Fact>
            <Fact label="Last data">
              {data.kind === "unknown" && "—"}
              {data.kind === "none" && <span className="text-neutral-400">none</span>}
              {data.kind === "at" && <span className={quiet ? "text-rose-300" : ""} title={data.at}>{agoFrom(data.at)}</span>}
              {quiet && <span data-no-data-alert className="ml-2 rounded-full border border-rose-700 bg-rose-950/50 px-2 py-0.5 text-[11px] text-rose-200">Leased, no data 2h+</span>}
            </Fact>
            <Fact label="Recording">{row.leased === undefined ? "—" : row.leased ? "Leased to a pod" : "Not leased"}</Fact>
            <Fact label="Vehicles">{row.vehicle_count}</Fact>
          </Facts>
        </Card>

        <Card title="Activity">
          <Facts>
            <Fact label="Drives">{d ? `${d.drive_count} · ${d.drive_miles_total.toFixed(0)} mi` : "…"}</Fact>
            <Fact label="Charges">{d ? `${d.charge_count} · ${d.charge_kwh_total.toFixed(0)} kWh` : "…"}</Fact>
            <Fact label="Samples">{d ? d.sample_count.toLocaleString() : "…"}</Fact>
            <Fact label="Telemetry span"><TelemetrySpan id={row.id} d={d} /></Fact>
            <Fact label="Imported rows">{d ? d.import_count : row.import_count}</Fact>
          </Facts>
        </Card>

        <Card title="Inactive-account purge">
          <div data-purge className="text-sm">
            {pg.state === "pending" ? (
              <p className={pg.daysLeft <= 30 ? "text-amber-300" : "text-neutral-200"}>
                {pg.daysLeft === 0 ? "Due for purge." : `Purged in ${pg.daysLeft} day${pg.daysLeft === 1 ? "" : "s"}.`}
                {pg.warned ? " A warning email was sent." : ""}
              </p>
            ) : (
              <p className="text-neutral-400">Not in scope: only accounts that never connected Rivian are purged (never admins or disabled accounts).</p>
            )}
          </div>
        </Card>
      </div>

      <Card title={`Vehicles (${d ? d.vehicles.length : "…"})`}>
        {!d ? <Spinner /> : d.vehicles.length === 0 ? <p className="text-sm text-neutral-400">No vehicles on file.</p> : (
          <ul className="space-y-2">
            {d.vehicles.map((v) => (
              <li key={v.id} className="rounded-md border border-neutral-800 px-3 py-2">
                <div className="flex flex-wrap items-baseline justify-between gap-2">
                  <span className="text-sm text-neutral-100">
                    {v.display_name || v.model || v.rivian_vehicle_id}
                    {v.model_year ? ` · ${v.model_year}` : ""}
                    {v.pack_kwh ? ` · ${v.pack_kwh.toFixed(0)} kWh` : ""}
                  </span>
                  <span className="flex flex-wrap items-center gap-2 text-xs text-neutral-400">
                    {v.driving && <span data-now="driving" className="rounded-full border border-sky-800 px-2 py-0.5 text-[11px] text-sky-300">driving now</span>}
                    {v.charging && <span data-now="charging" className="rounded-full border border-sky-800 px-2 py-0.5 text-[11px] text-sky-300">charging now</span>}
                    {/* the newest frame's state is only "now" while a pod streams this vehicle */}
                    {v.streaming === true && v.power_state === "sleep" && !v.driving && !v.charging && <span data-now="asleep">asleep</span>}
                    <span title={v.last_sample_at ?? ""}>{v.last_sample_at ? `last frame ${agoFrom(v.last_sample_at)}` : "no telemetry"}</span>
                  </span>
                </div>
                <div className="mt-1 flex flex-wrap gap-x-4 gap-y-0.5 text-xs text-neutral-400">
                  {v.vin && <span>VIN {v.vin}</span>}
                  <span>{v.drive_count} drives</span>
                  <span>{v.charge_count} charges</span>
                </div>
              </li>
            ))}
          </ul>
        )}
      </Card>

      {d?.signup_request && (
        <Card title="Signup origin">
          <p className="text-sm text-neutral-300">
            Requested {new Date(d.signup_request.requested_at).toLocaleString()} · <span className={d.signup_request.status === "approved" ? "text-emerald-300" : d.signup_request.status === "rejected" ? "text-rose-300" : "text-amber-300"}>{d.signup_request.status}</span>
            {d.signup_request.decided_at ? ` · decided ${new Date(d.signup_request.decided_at).toLocaleString()}` : ""}
          </p>
          {d.signup_request.message && <p className="mt-2 whitespace-pre-wrap rounded-md border border-neutral-800 p-2 text-xs text-neutral-300">{d.signup_request.message}</p>}
        </Card>
      )}

      <Card title="Admin history"><UserAuditHistory userID={row.id} bare /></Card>

        </div>
      </details>

      <ActionsCard back={back} row={row} adminCount={adminCount} currentUserID={currentUserID} needsReauth={conn.state === "reauth"} acts={acts} lineFix={line.fix} noteAt={noteAt} onAct={setNoteAt} />
    </>
  );
}

function Facts({ children }: { children: React.ReactNode }) {
  return <dl className="grid gap-x-6 gap-y-3 text-sm sm:grid-cols-2">{children}</dl>;
}
function Fact({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div>
      <dt className="text-xs text-neutral-400">{label}</dt>
      <dd className="text-neutral-100">{children}</dd>
    </div>
  );
}

function TelemetrySpan({ id, d }: { id: string; d: AdminUserDetail | undefined }) {
  if (!d) return <>…</>;
  if (!d.oldest_sample_at || !d.newest_sample_at) return <>no samples</>;
  const label = `${new Date(d.oldest_sample_at).toLocaleDateString()} → ${new Date(d.newest_sample_at).toLocaleDateString()}`;
  const logs = grafanaUserExploreURL(id, d.oldest_sample_at, d.newest_sample_at, "logs");
  const traces = grafanaUserExploreURL(id, d.oldest_sample_at, d.newest_sample_at, "traces");
  return (
    <>
      {label}
      {logs && <> · <a href={logs} target="_blank" rel="noopener noreferrer" className="text-emerald-300 underline underline-offset-2">logs ↗</a></>}
      {traces && <> · <a href={traces} target="_blank" rel="noopener noreferrer" className="text-emerald-300 underline underline-offset-2">traces ↗</a></>}
    </>
  );
}

type Pending = null | "promote" | "demote" | "toggle" | "delete";

// The account's actions: the everyday ones, then a danger zone (disable, delete) apart from them. Each asks first.
// The status line already carries its fix (Sync or Refresh) and View as; they aren't offered twice.
// An action's result or failure, shown where the action was started.
function ActionNote({ text }: { text: string }) {
  return (
    <p role="status" data-action-note className="mt-2 text-xs text-[var(--adm-dim)]">
      {text}
    </p>
  );
}

function ActionsCard({ back, row, adminCount, currentUserID, needsReauth, acts, lineFix, noteAt, onAct }: { back: string; row: AdminUserRow; adminCount: number; currentUserID: string; needsReauth: boolean; acts: ReturnType<typeof useUserActions>; lineFix: UserFix; noteAt: NoteAt; onAct: (at: NoteAt) => void }) {
  const navigate = useNavigate();
  const rivianActions = useRivianActions();
  const [pending, setPending] = useState<Pending>(null);
  const busy = acts.busyID === row.id;
  const isSelf = row.id === currentUserID;
  const lastAdmin = row.role === "admin" && adminCount <= 1;
  const name = row.display_name || row.username;
  const ask = (q: string, go: () => void) => (
    <div role="alertdialog" aria-label="Confirm" className="mt-3 rounded-md border border-rose-500/40 bg-rose-500/10 p-3 text-sm">
      <p className="font-medium text-rose-200">{q}</p>
      <div className="mt-2 flex gap-2">
        <button type="button" disabled={busy} onClick={() => { setPending(null); go(); }} className="rounded-md bg-rose-700 px-3 py-1.5 text-sm font-semibold text-white hover:bg-rose-600 disabled:opacity-50">Confirm</button>
        <button type="button" onClick={() => setPending(null)} className="rounded-md border border-neutral-700 px-3 py-1.5 text-sm text-neutral-200">Back</button>
      </div>
    </div>
  );
  return (
    <div data-user-actions className="space-y-5">
      <Section title="Other actions" id="user-actions">
        <div className="adm-card p-4">
          <div className="flex flex-wrap items-center gap-2">
            {row.role === "user" ? (
              <AdminButton disabled={busy} onClick={() => setPending("promote")}>Promote to admin…</AdminButton>
            ) : (
              <AdminButton disabled={busy || lastAdmin} title={lastAdmin ? "Cannot demote the last admin" : ""} onClick={() => setPending("demote")}>Demote to user…</AdminButton>
            )}
            {rivianActions && lineFix !== "sync" && <AdminButton disabled={busy} onClick={() => { onAct("other"); void acts.sync(row); }}>Sync Rivian</AdminButton>}
            {rivianActions && needsReauth && lineFix !== "refresh" && <AdminButton disabled={busy} onClick={() => { onAct("other"); void acts.refreshSession(row); }}>Refresh session</AdminButton>}
            <ResetAccess row={row} disabled={busy || isSelf} />
          </div>
          {!rivianActions && <p data-rivian-actions-note className="mt-2 text-xs text-[var(--adm-dim)]">Rivian actions run on rivolt.dev only</p>}
          {pending === "promote" && ask(`Make ${name} an admin?`, () => { onAct("other"); void acts.setRole(row, "admin"); })}
          {pending === "demote" && ask(`Remove admin from ${name}?`, () => { onAct("other"); void acts.setRole(row, "user"); })}
          {acts.note && noteAt === "other" && <ActionNote text={acts.note} />}
        </div>
      </Section>
      <Section title="Danger zone" id="user-danger">
        <div className="adm-card p-4" data-danger-zone>
          <div className="flex flex-wrap items-center gap-2">
            <AdminButton kind="danger" disabled={busy || (!row.disabled && (isSelf || lastAdmin))} title={!row.disabled && isSelf ? "Cannot disable your own account" : !row.disabled && lastAdmin ? "Cannot disable the last admin" : ""} onClick={() => setPending("toggle")}>
              {row.disabled ? "Enable account…" : "Disable account…"}
            </AdminButton>
            <AdminButton kind="danger" disabled={busy || isSelf || lastAdmin} title={isSelf ? "Cannot delete your own account" : lastAdmin ? "Cannot delete the last admin" : ""} onClick={() => setPending("delete")}>
              Delete user…
            </AdminButton>
          </div>
          {pending === "toggle" && ask(row.disabled ? `Let ${name} sign in again?` : `Block ${name} from signing in?`, () => { onAct("danger"); void acts.toggleDisabled(row); })}
          {pending === "delete" && (
            <div className="mt-3">
              <TypedConfirmDialog
                title={`Delete ${name}?`}
                detail="Their drives, charges and settings are removed permanently."
                phrase={row.email || row.username}
                confirmLabel="Delete user"
                onCancel={() => setPending(null)}
                onConfirm={() => { setPending(null); onAct("danger"); void acts.remove(row).then((ok) => ok && navigate(back)); }}
              />
            </div>
          )}
          {acts.note && noteAt === "danger" && <ActionNote text={acts.note} />}
        </div>
      </Section>
    </div>
  );
}
