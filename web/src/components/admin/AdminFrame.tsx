import type { ReactNode } from "react";
import { Link, NavLink } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { backend } from "../../lib/api";
import Logo from "../Logo";
import { SignOutButton } from "../SignOutButton";
import { ImpersonationBanner } from "../ImpersonationBanner";
import { ADMIN_NAV, externalLinks } from "../../lib/adminNav";
import { grafanaBaseURL } from "../../lib/config";
import "./admin.css";

// The admin site's one frame, the same on admin.rivolt.dev and at /admin on a self-hosted install (which has no admin
// host): a header with the name, where this is and which version, then the sections and the page. It mounts nothing that
// fetches user data (the admin host answers only /api/admin, /api/auth, /api/health and /api/config). Off the admin
// host there is a way back to the app instead of a bare sign-out. While viewing as a user the banner and its Exit sit at
// the top here too: an admin who comes back to /admin still viewing as someone (whoami answers as them, so the page
// says Not authorized) must have a way out other than signing out.
export function AdminFrame({ adminOnly, nav = true, children }: { adminOnly: boolean; nav?: boolean; children: ReactNode }) {
  const health = useQuery({ queryKey: ["health"], queryFn: () => backend.health(), staleTime: 5 * 60_000, retry: 0 });
  const v = health.data?.version;
  const version = v ? (v.startsWith("v") ? v : `v${v}`) : null;
  const host = typeof window === "undefined" ? "" : window.location.hostname;
  const links = externalLinks(grafanaBaseURL(), adminOnly);
  return (
    <div data-admin-frame data-admin-only-shell={adminOnly ? "" : undefined} className="flex min-h-dvh flex-col">
      <header className="sticky top-0 z-1100 border-b border-[var(--adm-line)] bg-[var(--adm-bg)]/90 backdrop-blur-sm app-safe-top">
        <ImpersonationBanner />
        <div className="mx-auto flex max-w-6xl flex-wrap items-center gap-x-3 gap-y-2 px-4 py-3">
          <Link to="/admin" className="flex items-center gap-2 font-semibold tracking-tight text-[var(--adm-ink)]">
            <Logo size={22} className="text-[var(--adm-ok)]" />
            <span>Rivolt <span className="font-medium text-[var(--adm-label)]">· Admin</span></span>
          </Link>
          <span data-admin-where className="adm-chip" title="This host and the running version">
            {host || "admin"}{version ? ` · ${version}` : ""}
          </span>
          <span className="flex-1" />
          {!adminOnly && (
            <Link to="/" className="text-sm text-[var(--adm-dim)] underline-offset-2 hover:text-[var(--adm-ink)] hover:underline">
              Back to Rivolt
            </Link>
          )}
          <SignOutButton />
        </div>
      </header>
      <div className="mx-auto flex w-full max-w-6xl flex-1 flex-col gap-4 px-4 py-4 md:py-6 lg:flex-row lg:items-start">
        {nav && (
          <nav aria-label="Admin pages" data-admin-nav className="adm-nav lg:sticky lg:top-20 lg:w-52 lg:shrink-0">
            <div className="flex flex-wrap gap-x-5 gap-y-3 lg:flex-col lg:gap-3">
              {ADMIN_NAV.map((g) => (
                <div key={g.label}>
                  <div className="adm-group">{g.label}</div>
                  <ul className="mt-1 flex flex-wrap gap-0.5 lg:flex-col">
                    {g.items.map((i) => (
                      <li key={i.id}>
                        <NavLink to={i.path} end={i.id !== "users"}>{i.label}</NavLink>
                      </li>
                    ))}
                  </ul>
                </div>
              ))}
              {links.length > 0 && (
                <div>
                  <div className="adm-group">External</div>
                  <ul className="mt-1 flex flex-wrap gap-0.5 lg:flex-col">
                    {links.map((l) => (
                      <li key={l.href}>
                        <a href={l.href} target="_blank" rel="noopener noreferrer">{l.label} ↗</a>
                      </li>
                    ))}
                  </ul>
                </div>
              )}
            </div>
          </nav>
        )}
        <main data-app-main className="min-w-0 flex-1 space-y-4">{children}</main>
      </div>
    </div>
  );
}
