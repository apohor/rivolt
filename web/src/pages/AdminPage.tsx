import { useMemo } from "react";
import { Link, Navigate, NavLink, useLocation, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { keepPreviousData, useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { backend, type AdminUserRow } from "../lib/api";
import { formatDateTime } from "../lib/format";
import { Card, ErrorBox, PageHeader, Spinner } from "../components/ui";
import { useUserActions } from "../components/admin/useUserActions";
import { useUserCounts } from "../lib/adminUsersQuery";
import UserPage from "./admin/UserPage";
import { UsersList } from "../components/admin/UsersList";
import AddUser from "../components/admin/AddUser";
import { SignupsNext } from "../components/AdminSignupsNext";
import { FlagsNext } from "../components/AdminFlagsNext";
import { AdminSimCard } from "../components/AdminSimCard";
import { AuditNext } from "../components/AdminAuditNext";
import { HomeNext } from "../components/AdminHomeNext";
import { ConfigSettings } from "../components/admin/ConfigSettings";
import { ActivityPage, ErrorsPage, VehiclesPage } from "../components/admin/FleetPages";
import { PodsCard } from "../components/admin/PodsCard";
import { DeployConfigPage } from "../components/admin/DeployConfigPage";
import { ADMIN_NAV, externalLinks, legacyHashPath, sectionForPath, sectionPath } from "../lib/adminNav";
import { grafanaBaseURL, useAdminOnly } from "../lib/config";
import { AIProvidersPanel, RecapWeatherPanel, GPSAccuracyPanel } from "../components/admin/RuntimePanels";
import { adminApi } from "../lib/adminApi";

// AdminPage is gated server-side by requireAdminMW + client-side by
// the AppLayout nav check. We still defensively render an
// "unauthorized" message if a non-admin reaches this route directly
// (e.g. by typing /admin into the URL); the API calls would 403
// anyway but the empty-state is more honest than a list-of-errors.
export default function AdminPage() {
  const me = useQuery({
    queryKey: ["auth", "me"],
    queryFn: () => backend.whoami(),
    staleTime: 5 * 60_000,
  });
  if (me.isLoading) return <Spinner />;
  if (!me.data || me.data.role !== "admin") {
    return (
      <div className="space-y-4">
        <PageHeader title="Admin" />
        <Card title="Not authorized">
          <p className="text-sm text-neutral-400">
            This page is only available to administrators.
          </p>
        </Card>
      </div>
    );
  }
  return (
    <div className="space-y-4">
      <PageHeader title="Admin" />
      <AdminSections currentUserID={me.data.user_id} />
    </div>
  );
}

// AdminSections is the admin site's frame: a sidebar of grouped sections (lib/adminNav), each at its
// own URL, and the section the URL names. The sidebar needs room (a container query, not the
// viewport: inside the user app's own sidebar there is less): narrower, it becomes a row of links
// above the section.
function AdminSections({ currentUserID }: { currentUserID: string }) {
  const navigate = useNavigate();
  const { pathname, hash } = useLocation();
  const userID = useParams().id;
  const adminOnly = useAdminOnly();
  // Old links kept the tab in the hash (/admin#ai): open the same view at its new path.
  const legacy = legacyHashPath(pathname, hash);
  if (legacy) return <Navigate to={legacy} replace />;
  const section = sectionForPath(pathname);
  const links = externalLinks(grafanaBaseURL(), !adminOnly.loading && adminOnly.only);

  return (
    <div className="@container">
    <div className="flex flex-col gap-4 @5xl:flex-row @5xl:items-start">
      <nav aria-label="Admin pages" data-admin-nav className="@5xl:sticky @5xl:top-20 @5xl:w-52 @5xl:shrink-0">
        <div data-scroll-x className="flex gap-4 overflow-x-auto pb-1 @5xl:flex-col @5xl:gap-3 @5xl:overflow-visible @5xl:pb-0">
          {ADMIN_NAV.map((g) => (
            <div key={g.label} className="shrink-0">
              <div className="px-2 text-[11px] font-medium uppercase tracking-wide text-neutral-500">{g.label}</div>
              <ul className="mt-1 flex gap-1 @5xl:flex-col @5xl:gap-0.5">
                {g.items.map((i) => (
                  <li key={i.id}>
                    <NavLink
                      to={i.path}
                      end={i.id !== "users"}
                      className={({ isActive }) =>
                        `block whitespace-nowrap rounded-md px-2 py-1.5 text-sm transition-colors ${
                          isActive ? "bg-neutral-800 text-neutral-100" : "text-neutral-400 hover:bg-neutral-900 hover:text-neutral-200"
                        }`
                      }
                    >
                      {i.label}
                    </NavLink>
                  </li>
                ))}
              </ul>
            </div>
          ))}
          {links.length > 0 && (
            <div className="shrink-0">
              <div className="px-2 text-[11px] font-medium uppercase tracking-wide text-neutral-500">External</div>
              <ul className="mt-1 flex gap-1 @5xl:flex-col @5xl:gap-0.5">
                {links.map((l) => (
                  <li key={l.href}>
                    <a
                      href={l.href}
                      target="_blank"
                      rel="noopener noreferrer"
                      className="block whitespace-nowrap rounded-md px-2 py-1.5 text-sm text-neutral-400 hover:bg-neutral-900 hover:text-neutral-200"
                    >
                      {l.label} ↗
                    </a>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
      </nav>
      <div className="min-w-0 flex-1 space-y-4">
        {section === null && (
          <Card title="Not found">
            <p className="text-sm text-neutral-400">
              There is no admin page here. <Link to="/admin" className="text-emerald-300 underline underline-offset-2">Go to Home</Link>
            </p>
          </Card>
        )}
        {section === "home" && <HomeNext goTo={(t) => navigate(sectionPath(t === "operations" ? "flags" : "users"))} />}
        {section === "users" && userID && <UserPage currentUserID={currentUserID} />}
        {section === "users" && !userID && (
          <>
            <Card title="Users">
              <AddUser />
              <UsersPanel onOpen={(id, from) => navigate(`/admin/users/${id}`, { state: { from } })} />
            </Card>
            <IdpFailuresPanel />
          </>
        )}
        {section === "signups" && <SignupsNext />}
        {section === "vehicles" && (
          <>
            <PodsCard />
            <VehiclesPage />
          </>
        )}
        {section === "activity" && <ActivityPage />}
        {section === "errors" && <ErrorsPage />}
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
      </div>
    </div>
    </div>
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
