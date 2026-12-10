import { useMemo } from "react";
import { Link, Navigate, useLocation, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { keepPreviousData, useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { backend, type AdminUserRow } from "../lib/api";
import { formatDateTime } from "../lib/format";
import { Card, ErrorBox, Spinner } from "../components/ui";
import { useUserActions } from "../components/admin/useUserActions";
import { useUserCounts } from "../lib/adminUsersQuery";
import UserPage from "./admin/UserPage";
import { UsersList } from "../components/admin/UsersList";
import AddUser from "../components/admin/AddUser";
import { SignupsNext } from "../components/AdminSignupsNext";
import { AdminFrame } from "../components/admin/AdminFrame";
import { useSystemTheme } from "../lib/theme";
import { FlagsNext } from "../components/AdminFlagsNext";
import { AdminSimCard } from "../components/AdminSimCard";
import { AuditNext } from "../components/AdminAuditNext";
import { StatusPage } from "../components/admin/StatusPage";
import { UsagePage } from "../components/admin/UsagePage";
import { ConfigSettings } from "../components/admin/ConfigSettings";
import { ActivityPage, ErrorsPage, VehiclesPage } from "../components/admin/FleetPages";
import { PodsCard } from "../components/admin/PodsCard";
import { DeployConfigPage } from "../components/admin/DeployConfigPage";
import { redirectPath, sectionForPath } from "../lib/adminNav";
import { useAdminOnly } from "../lib/config";
import { AIProvidersPanel, RecapWeatherPanel, GPSAccuracyPanel } from "../components/admin/RuntimePanels";
import { adminApi } from "../lib/adminApi";

// AdminPage is gated server-side by requireAdminMW; the page checks the role too so a non-admin who types /admin sees
// "not authorized" instead of a list of 403s. It renders in the admin frame (components/admin/AdminFrame), outside the
// driver app's layout, on the admin host and on a self-hosted install alike. On the admin host a visitor who got through
// the edge with no Rivolt session (whoami answers "nobody") is sent to sign in and brought back to the page asked for.
export default function AdminPage() {
  const adminOnly = useAdminOnly();
  const location = useLocation();
  useSystemTheme(true);
  const me = useQuery({
    queryKey: ["auth", "me"],
    queryFn: () => backend.whoami(),
    staleTime: 5 * 60_000,
  });
  if (me.isLoading || adminOnly.loading) return <div className="p-4"><Spinner /></div>;
  // Back to the page asked for (path, query and hash) after signing in, not just /admin.
  if (adminOnly.only && me.data === null) return <Navigate to={`/login?next=${encodeURIComponent(location.pathname + location.search + location.hash)}`} replace />;
  if (!me.data || me.data.role !== "admin") {
    return (
      <AdminFrame adminOnly={adminOnly.only} nav={false}>
        <Card title="Not authorized">
          <p className="text-sm text-neutral-400">
            This page is only available to administrators.
          </p>
        </Card>
      </AdminFrame>
    );
  }
  return (
    <AdminFrame adminOnly={adminOnly.only}>
      <AdminSections currentUserID={me.data.user_id} />
    </AdminFrame>
  );
}

// AdminSections is the page the URL names (lib/adminNav), inside the frame's sidebar.
function AdminSections({ currentUserID }: { currentUserID: string }) {
  const navigate = useNavigate();
  const { pathname, search, hash } = useLocation();
  const userID = useParams().id;
  // Old links (the pages before these six, and /admin#ai from before the sidebar) open the same view at its new path.
  const moved = redirectPath(pathname, search, hash);
  if (moved) return <Navigate to={moved} replace />;
  const section = sectionForPath(pathname);

  return (
      <>
        {section === null && (
          <Card title="Not found">
            <p className="text-sm text-neutral-400">
              There is no admin page here. <Link to="/admin" className="text-emerald-300 underline underline-offset-2">Go to Status</Link>
            </p>
          </Card>
        )}
        {section === "status" && <StatusPage />}
        {section === "usage" && <UsagePage />}
        {section === "problems" && (
          <>
            <ErrorsPage />
            <IdpFailuresPanel />
          </>
        )}
        {section === "users" && userID && <UserPage currentUserID={currentUserID} />}
        {section === "users" && !userID && (
          <>
            <Card title="Users">
              <AddUser />
              <UsersPanel onOpen={(id, from) => navigate(`/admin/users/${id}`, { state: { from } })} />
            </Card>
          </>
        )}
        {section === "signups" && <SignupsNext />}
        {section === "pods" && <PodsCard />}
        {section === "vehicles" && <VehiclesPage />}
        {section === "activity" && <ActivityPage />}
        {section === "settings" && <ConfigSettings />}
        {section === "deploy" && <DeployConfigPage />}
        {section === "ai" && (
          <Card title="AI providers">
            <AIProvidersPanel />
          </Card>
        )}
        {section === "flags" && (
          <>
            <FlagsNext />
            <AdminSimCard />
          </>
        )}
        {section === "audit" && <AuditNext />}
        {section === "tuning" && (
          <>
            <Card title="Recap weather">
              <RecapWeatherPanel />
            </Card>
            <Card title="GPS accuracy thresholds">
              <GPSAccuracyPanel />
            </Card>
          </>
        )}
      </>
  );
}


// The Users tab: the list, with each user's status and quick actions. A click (or the name link)
// opens /admin/users/:id, the user's own page. The server searches, filters and pages, for the ?q and
// ?f the list keeps in the URL; "Show more" loads the next page.
function UsersPanel({ onOpen }: { onOpen: (id: string, from: string) => void }) {
  const [params] = useSearchParams();
  const q = (params.get("q") ?? "").trim();
  const f = params.get("f") ?? "all";
  const pages = useInfiniteQuery({
    queryKey: ["admin", "users", "list", f, q],
    queryFn: ({ pageParam }) => adminApi.adminListUsers({ q, f, limit: USERS_PAGE, cursor: pageParam }),
    initialPageParam: "",
    getNextPageParam: (last) => last.next_cursor || undefined,
    placeholderData: keepPreviousData,
  });
  const counts = useUserCounts();
  const acts = useUserActions();
  const rows: AdminUserRow[] = useMemo(() => pages.data?.pages.flatMap((p) => p.users) ?? [], [pages.data]);
  if (pages.isLoading) return <Spinner />;
  if (pages.isError) return <ErrorBox title="Failed to load users" detail={String(pages.error)} />;
  // The server refuses to demote, disable or delete the last admin; the list mirrors it by disabling the buttons.
  const adminCount = counts.data?.active_admins ?? 0;
  return (
    <div className="space-y-3">
      <UsersList
        rows={rows}
        counts={pages.data?.pages[0]?.counts ?? counts.data}
        loading={pages.isPlaceholderData}
        more={pages.hasNextPage ? { loading: pages.isFetchingNextPage, load: () => void pages.fetchNextPage() } : null}
        onSelect={onOpen}
        busyID={acts.busyID}
        adminCount={adminCount}
        actions={{
          sync: (u) => void acts.sync(u),
          refresh: (u) => void acts.refreshSession(u),
          toggleDisabled: (u) => void acts.toggleDisabled(u),
          remove: (u) => void acts.remove(u),
        }}
      />
      {acts.note && <p role="status" className="text-xs text-neutral-300">{acts.note}</p>}
    </div>
  );
}

const USERS_PAGE = 50;

// SignupRequestsPanel renders the pre-account waitlist. Approve mints
// a single-use invite code, links it on the row, and triggers an
// email to the requester via Resend. The mint result is reflected in
// the row immediately so the admin can copy the code if the email
// failed to send (the response carries email_sent=false in that case).
// IdpFailuresPanel lists identity-provider deletes that failed after
// the Rivolt account was removed, with a Retry per row. Rows whose
// account exists again get no Retry: delete that account instead.
export function IdpFailuresPanel() {
  const qc = useQueryClient();
  const list = useQuery({
    queryKey: ["admin", "idp-failures"],
    queryFn: () => adminApi.adminIdpFailures(),
    retry: 1,
  });
  const retry = useMutation({
    mutationFn: (id: string) => adminApi.adminRetryIdpFailure(id),
    onSettled: () => qc.invalidateQueries({ queryKey: ["admin", "idp-failures"] }),
  });
  const rows = list.data ?? [];
  if (list.isLoading) return null;
  if (list.isError) {
    return (
      <Card title="Sign-in removal failures">
        <p className="text-xs text-neutral-500">Couldn&apos;t load the failure list.</p>
      </Card>
    );
  }
  return (
    <Card title="Sign-in removal failures">
      {rows.length === 0 ? (
        <p className="text-xs text-neutral-500">None. Every deleted account&apos;s sign-in was removed.</p>
      ) : (
        <ul className="divide-y divide-neutral-800">
          {rows.map((r) => {
            const busy = retry.isPending && retry.variables === r.id;
            const failedAgain = retry.isError && retry.variables === r.id;
            return (
              <li key={r.id} className="flex flex-wrap items-start justify-between gap-2 py-2 text-sm">
                <div className="min-w-0">
                  <div className="text-neutral-100">{r.username}</div>
                  <div className="text-xs text-neutral-500">
                    {r.attempts} {r.attempts === 1 ? "attempt" : "attempts"} · last tried{" "}
                    {formatDateTime(r.last_tried)}
                  </div>
                  <div className="break-words text-xs text-rose-300">{r.error}</div>
                  {r.account_exists && (
                    <div className="mt-1 text-xs text-amber-300">
                      This person signed in again and has a Rivolt account. Delete that account instead of retrying.
                    </div>
                  )}
                  {failedAgain && (
                    <div role="status" className="text-xs text-amber-300">
                      Still failing: {String(retry.error)}
                    </div>
                  )}
                </div>
                {!r.account_exists && (
                  <button
                    type="button"
                    disabled={busy}
                    onClick={() => retry.mutate(r.id)}
                    className="rounded-md border border-neutral-700 px-2 py-1 text-xs text-neutral-200 hover:bg-neutral-800 disabled:opacity-50"
                  >
                    {busy ? "Retrying…" : "Retry"}
                  </button>
                )}
              </li>
            );
          })}
        </ul>
      )}
    </Card>
  );
}
