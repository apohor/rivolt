import { useMemo } from "react";
import { Link, Navigate, useLocation, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { keepPreviousData, useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { backend, type AdminUserRow } from "../lib/api";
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
import { ProblemsPage } from "../components/admin/ProblemsPage";
import { UsagePage } from "../components/admin/UsagePage";
import { ConfigSettings } from "../components/admin/ConfigSettings";
import { ActivityPage, VehiclesPage } from "../components/admin/FleetPages";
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
        {section === "problems" && <ProblemsPage />}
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
