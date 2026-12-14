import { useRefreshListsWhenSessionCloses } from "../lib/activityLists";
import { useAccountUnits } from "../lib/accountUnits";
import { claimCardHeights } from "../lib/nowCardSize";
import { rememberAppSeen, useSystemTheme } from "../lib/theme";
import { Footer } from "../components/Footer";
import { lazy, Suspense, useEffect } from "react";
import { Navigate, NavLink, Outlet, useNavigate, useLocation } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { backend } from "../lib/api";
import { useAdminOnly, useTripPlannerEnabled } from "../lib/config";
import { navPrefetch, pageLoaders } from "../lib/pageLoaders";
import { useImpersonationTarget } from "../lib/impersonation";
import { ImpersonationBanner } from "../components/ImpersonationBanner";
import { Spinner } from "../components/ui";
import Logo from "../components/Logo";
// Only shown in iOS Safari outside the installed app; renders nothing elsewhere.
const IOSInstallBanner = lazy(() => import("../components/IOSInstallBanner"));
import { activeTab, buildTabs } from "./tabs";
import { BottomTabBar, SideRail, SubNav } from "./TabShell";
import DegradedBanner from "./DegradedBanner";
import { PlanNotice } from "../components/PlanNotice";
import { PausedView } from "../components/PausedView";
import { planState } from "../lib/plan";
import { ThemeSwitch } from "../components/ThemeSwitch";
import { ProTierLink } from "../components/ProTierLink";

// Warm a route's lazy chunk before the user clicks. The dynamic
// import is module-cached, so repeat calls are cheap no-ops; firing on
// hover/focus means the chunk is usually ready by click time, removing
// the Suspense flash on first navigation to each page.
function prefetchRoute(to: string) {
  const key = navPrefetch[to];
  if (key) void pageLoaders[key]();
}

function UserLayout() {
  const navigate = useNavigate();
  const location = useLocation();
  const me = useQuery({
    queryKey: ["auth", "me"],
    queryFn: () => backend.whoami(),
    staleTime: 5 * 60_000,
  });

  // Redirect to onboarding stepper when a freshly created account
  // logs in for the first time. The backend back-fills existing users
  // as completed=true in migration 0026, so only brand-new signups
  // will see this. We guard on me.data being loaded (not null) so the
  // redirect doesn't fire in no-auth / dev mode where whoami returns null.
  // Never while an admin is viewing as someone: the target's onboarding can't be completed from a
  // read-only view (POST /api/onboarding/complete is refused), so the redirect would trap the admin.
  const impersonating = useImpersonationTarget();
  // A paused account (Pro-only model) is shown the paused view in place of its pages; Settings stays (plan, export, deletion).
  const plan = planState(me.data);
  const paused = plan.kind === "paused" && !impersonating ? plan : null;
  // The units follow the account (not while an admin views as someone: that must not change their units).
  useAccountUnits(impersonating ? null : me.data);
  // The Now card's remembered heights are this account's: another account signing in on the browser starts clean.
  const signedInAs = me.data?.user_id;
  useEffect(() => {
    if (signedInAs) claimCardHeights(signedInAs);
  }, [signedInAs]);
  useEffect(() => {
    if (impersonating) return;
    if (me.data && me.data.onboarding_completed === false) {
      navigate("/onboarding", { replace: true });
    }
  }, [me.data, navigate, location.pathname, impersonating]);

  const tripPlannerEnabled = useTripPlannerEnabled();
  useSystemTheme(true);
  useEffect(rememberAppSeen, []);
  const tabs = buildTabs({
    tripPlannerEnabled,
    isAdmin: me.data?.role === "admin",
    liveAvailable: !impersonating,
  });
  const current = activeTab(tabs, location.pathname);
  return (
    <div className="min-h-full flex flex-col">
      <ImpersonationBanner />
      <Suspense fallback={null}>
        <IOSInstallBanner />
      </Suspense>
      <header className="border-b border-neutral-800 bg-neutral-950/80 backdrop-blur-sm sticky top-0 z-1100 app-safe-top">
        {/* Narrower than 200 CSS px (a phone at Safari's aA 300 %) the name goes (it stays the link's accessible name) so the settings button fits. */}
        <div className="mx-auto flex max-w-6xl items-center justify-between gap-4 px-4 py-3 max-[200px]:gap-2 max-[200px]:px-3">
          <NavLink
            to="/"
            className="flex items-center gap-2 font-semibold tracking-tight text-neutral-100 hover:text-emerald-300 transition-colors shrink-0"
          >
            <Logo size={22} className="text-emerald-400" />
            <span className="max-[359px]:sr-only">Rivolt</span>
          </NavLink>
          <div className="flex items-center gap-2 max-[200px]:gap-1">
          <ThemeSwitch />
          <ProTierLink />
          {/* Settings, one tap from every screen (the person icon, as on the iPhone). The Settings sub-link under Truck stays. */}
          <NavLink
            to="/settings"
            aria-label="Settings"
            data-settings-button
            className="-my-3 -mr-2 flex h-11 w-11 shrink-0 items-center justify-center"
          >
            {({ isActive }) => (
              <span
                className={`flex h-9 w-9 items-center justify-center rounded-full transition-colors ${
                  isActive ? "bg-neutral-800 text-emerald-300" : "text-neutral-300 hover:bg-neutral-900 hover:text-neutral-100"
                }`}
              >
                <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <circle cx="12" cy="8" r="4" />
                  <path d="M4 20c0-3.6 3.6-6 8-6s8 2.4 8 6" />
                </svg>
              </span>
            )}
          </NavLink>
          </div>
        </div>
      </header>
      <div className="mx-auto flex w-full max-w-6xl flex-1 gap-6 px-4 max-[200px]:px-3">
        <SideRail tabs={tabs} active={current?.key} onPrefetch={prefetchRoute} />
        {/* pb-24 on mobile keeps the last row clear of the fixed tab bar. */}
        <main data-app-main className="min-w-0 flex-1 py-4 pb-[calc(5.5rem+env(safe-area-inset-bottom))] md:py-6 md:pb-6">
          {!paused && <DegradedBanner />}
          <PlanNotice />
          <SubNav tab={current} onPrefetch={prefetchRoute} />
          {paused && !location.pathname.startsWith("/settings") ? <PausedView state={paused} /> : <Outlet />}
        </main>
      </div>
      {/* The footer clears the fixed tab bar (56 px) and the home indicator, not just a fixed 64 px. */}
      <div className="pb-[calc(4.5rem+env(safe-area-inset-bottom))] md:pb-0">
        <Footer />
      </div>
      <BottomTabBar tabs={tabs} active={current?.key} onPrefetch={prefetchRoute} />
    </div>
  );
}


// The layout of the driver app's routes. The admin page is not one of them: it has its own frame. On the admin site
// (features.admin_only) App sends every user path to /admin, so reaching this layout there means a stale link: go to
// /admin without mounting anything that fetches user data. While an admin is viewing as a user the user pages render
// as they do on rivolt.dev.
export default function AppLayout() {
  // The drive and charge lists refresh when a drive or charge ends, wherever the user is.
  useRefreshListsWhenSessionCloses();
  const adminOnly = useAdminOnly();
  const impersonating = useImpersonationTarget();
  if (adminOnly.loading) return <div className="p-4"><Spinner /></div>;
  if (adminOnly.only && !impersonating) return <Navigate to="/admin" replace />;
  return <UserLayout />;
}
