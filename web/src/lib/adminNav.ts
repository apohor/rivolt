// The admin site's navigation: its sections, grouped as in the sidebar, each at its own URL so a
// view can be linked and the back button moves between them. Pure data and path rules, so the
// sidebar and the tests share them.

export type AdminSection = "home" | "signups" | "users" | "vehicles" | "activity" | "errors" | "settings" | "ai" | "flags" | "tuning" | "deploy" | "audit";

export type AdminNavItem = { id: AdminSection; label: string; path: string };
export type AdminNavGroup = { label: string; items: AdminNavItem[] };

export const ADMIN_NAV: AdminNavGroup[] = [
  { label: "Overview", items: [{ id: "home", label: "Home", path: "/admin" }] },
  {
    label: "People",
    items: [
      { id: "users", label: "Users", path: "/admin/users" },
      { id: "vehicles", label: "Vehicles", path: "/admin/vehicles" },
      { id: "signups", label: "Signups", path: "/admin/signups" },
    ],
  },
  {
    label: "Activity",
    items: [
      { id: "activity", label: "Live activity", path: "/admin/activity" },
      { id: "errors", label: "Errors", path: "/admin/errors" },
    ],
  },
  {
    label: "Configuration",
    items: [
      { id: "settings", label: "All settings", path: "/admin/config" },
      { id: "flags", label: "Kill switch and flags", path: "/admin/config/flags" },
      { id: "ai", label: "AI providers", path: "/admin/config/ai" },
      { id: "tuning", label: "Tuning", path: "/admin/config/tuning" },
      { id: "deploy", label: "Deploy config", path: "/admin/config/deploy" },
    ],
  },
  { label: "Audit", items: [{ id: "audit", label: "Audit log", path: "/admin/audit" }] },
];

const ITEMS: AdminNavItem[] = ADMIN_NAV.flatMap((g) => g.items);

export function sectionPath(id: AdminSection): string {
  return ITEMS.find((i) => i.id === id)!.path;
}

// The section a path shows, or null for a path under /admin that is not a section (the page then
// shows "not found" instead of quietly showing Home).
export function sectionForPath(pathname: string): AdminSection | null {
  const p = pathname.replace(/\/+$/, "") || "/";
  if (p === "/admin") return "home";
  if (p === "/admin/users" || p.startsWith("/admin/users/")) return "users";
  const hit = ITEMS.find((i) => i.id !== "home" && i.path === p);
  return hit ? hit.id : null;
}

// Links from before the sidebar kept the tab in the hash (/admin#ai). They still open the same view.
const LEGACY_HASH: Record<string, AdminSection> = {
  home: "home",
  signups: "signups",
  users: "users",
  ai: "ai",
  operations: "flags",
  tuning: "tuning",
  audit: "audit",
};

export function legacyHashPath(pathname: string, hash: string): string | null {
  if ((pathname.replace(/\/+$/, "") || "/") !== "/admin") return null;
  const id = LEGACY_HASH[hash.replace(/^#/, "")];
  return id ? sectionPath(id) : null;
}

// Pages outside the admin app, linked from the sidebar. The failover status page is its own edge
// Worker on this host (admin.rivolt.dev/dr): it keeps working when the lab, and this app, are down.
// The admin app only links to it and never starts a failover or switchover.
export type AdminExternalLink = { label: string; href: string };

// /dr exists only on the admin host, so the link shows only in admin-only mode.
export function externalLinks(grafanaBase: string, adminOnly: boolean): AdminExternalLink[] {
  const out: AdminExternalLink[] = adminOnly ? [{ label: "Failover status", href: "/dr" }] : [];
  if (grafanaBase) out.push({ label: "Grafana", href: grafanaBase });
  return out;
}
