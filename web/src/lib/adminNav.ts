// The admin site's navigation: six pages, each with its tabs, every tab at its own URL so a view can be linked and the
// back button moves between them. Older URLs (before the six pages, and the hash links from before the sidebar) redirect
// to where that view lives now, so bookmarks and links in alerts keep working. Pure data and path rules, so the frame,
// the page and the tests share them.

export type AdminPageId = "status" | "problems" | "people" | "fleet" | "settings" | "audit";
export type AdminSection =
  | "status"
  | "problems"
  | "users"
  | "signups"
  | "usage"
  | "pods"
  | "vehicles"
  | "activity"
  | "settings"
  | "ai"
  | "tuning"
  | "deploy"
  | "audit";

export type AdminTab = { id: AdminSection; label: string; path: string };
export type AdminPageDef = { id: AdminPageId; label: string; path: string; tabs: AdminTab[] };

export const ADMIN_PAGES: AdminPageDef[] = [
  { id: "status", label: "Status", path: "/admin", tabs: [{ id: "status", label: "Status", path: "/admin" }] },
  { id: "problems", label: "Problems", path: "/admin/problems", tabs: [{ id: "problems", label: "Problems", path: "/admin/problems" }] },
  {
    id: "people",
    label: "People",
    path: "/admin/users",
    tabs: [
      { id: "users", label: "Users", path: "/admin/users" },
      { id: "signups", label: "Signups", path: "/admin/signups" },
      { id: "usage", label: "Usage", path: "/admin/usage" },
    ],
  },
  {
    id: "fleet",
    label: "Fleet",
    path: "/admin/fleet",
    tabs: [
      { id: "pods", label: "Pods", path: "/admin/fleet" },
      { id: "vehicles", label: "Vehicles", path: "/admin/fleet/vehicles" },
      { id: "activity", label: "Activity", path: "/admin/fleet/activity" },
    ],
  },
  {
    id: "settings",
    label: "Settings",
    path: "/admin/settings",
    tabs: [
      { id: "settings", label: "Runtime", path: "/admin/settings" },
      { id: "ai", label: "AI providers", path: "/admin/settings/ai" },
      { id: "tuning", label: "Tuning", path: "/admin/settings/tuning" },
      { id: "deploy", label: "Deploy", path: "/admin/settings/deploy" },
    ],
  },
  { id: "audit", label: "Audit", path: "/admin/audit", tabs: [{ id: "audit", label: "Audit", path: "/admin/audit" }] },
];

// The phone bar holds the first four pages and More; the rest open from More.
export const PHONE_BAR: AdminPageId[] = ["status", "problems", "people", "fleet"];

const TABS: { tab: AdminTab; page: AdminPageDef }[] = ADMIN_PAGES.flatMap((page) => page.tabs.map((tab) => ({ tab, page })));

const trim = (pathname: string) => pathname.replace(/\/+$/, "") || "/";

export function sectionPath(id: AdminSection): string {
  return TABS.find((t) => t.tab.id === id)!.tab.path;
}

// The section a path shows, or null for a path under /admin that is not a section (the page then shows "not found"
// instead of quietly showing Status).
export function sectionForPath(pathname: string): AdminSection | null {
  const p = trim(pathname);
  if (p === "/admin/users" || p.startsWith("/admin/users/")) return "users";
  const hit = TABS.find((t) => t.tab.path === p);
  return hit ? hit.tab.id : null;
}

export function pageForSection(id: AdminSection): AdminPageDef {
  return TABS.find((t) => t.tab.id === id)!.page;
}

// Where each URL from before the six pages lives now.
const MOVED: Record<string, string> = {
  "/admin/vehicles": "/admin/fleet/vehicles",
  "/admin/activity": "/admin/fleet/activity",
  "/admin/errors": "/admin/problems",
  "/admin/config": "/admin/settings",
  // The kill switch and flags page is gone: every setting is edited on Settings › Runtime, through the registry.
  "/admin/config/flags": "/admin/settings",
  "/admin/settings/flags": "/admin/settings",
  "/admin/config/ai": "/admin/settings/ai",
  "/admin/config/tuning": "/admin/settings/tuning",
  "/admin/config/deploy": "/admin/settings/deploy",
};

// Links from before the sidebar kept the tab in the hash (/admin#ai).
const LEGACY_HASH: Record<string, AdminSection> = {
  home: "status",
  signups: "signups",
  users: "users",
  ai: "ai",
  operations: "settings",
  tuning: "tuning",
  audit: "audit",
};

// The URL an old link should land on now, keeping its query (?revert=, ?q=, ?f=), or null when the path is current.
export function redirectPath(pathname: string, search = "", hash = ""): string | null {
  const p = trim(pathname);
  if (p === "/admin") {
    const id = LEGACY_HASH[hash.replace(/^#/, "")];
    return id ? sectionPath(id) + search : null;
  }
  const to = MOVED[p];
  return to ? to + search + hash : null;
}

// Pages outside the admin app. The failover status page is its own edge Worker on this host (admin.rivolt.dev/dr): it
// keeps working when the lab, and this app, are down. The admin app only links to it and never starts a failover or
// switchover.
export type AdminExternalLink = { label: string; href: string };

// /dr exists only on the admin host, so the link shows only in admin-only mode.
export function externalLinks(grafanaBase: string, adminOnly: boolean): AdminExternalLink[] {
  const out: AdminExternalLink[] = adminOnly ? [{ label: "Failover status", href: "/dr" }] : [];
  if (grafanaBase) out.push({ label: "Grafana", href: grafanaBase });
  return out;
}
