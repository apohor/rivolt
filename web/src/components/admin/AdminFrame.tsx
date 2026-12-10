import type { ReactNode } from "react";
import { useEffect, useRef, useState } from "react";
import { Link, useLocation } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { drBadge, fetchDRStatus } from "../../lib/drStatus";
import { backend } from "../../lib/api";
import Logo from "../Logo";
import { SignOutButton } from "../SignOutButton";
import { ImpersonationBanner } from "../ImpersonationBanner";
import { ADMIN_PAGES, PHONE_BAR, externalLinks, pageForSection, sectionForPath, type AdminExternalLink, type AdminPageId } from "../../lib/adminNav";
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
  const { pathname } = useLocation();
  const section = sectionForPath(pathname);
  const page = section ? pageForSection(section) : null;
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
          {adminOnly && <FailoverChip />}
          <span className="flex-1" />
          {!adminOnly && (
            <Link to="/" className="text-sm text-[var(--adm-dim)] underline-offset-2 hover:text-[var(--adm-ink)] hover:underline">
              Back to Rivolt
            </Link>
          )}
          <SignOutButton />
        </div>
      </header>
      <div className={`mx-auto flex w-full max-w-6xl flex-1 flex-col gap-4 px-4 py-4 md:flex-row md:items-start md:py-6 ${nav ? "pb-24 md:pb-6" : ""}`}>
        {nav && (
          <nav aria-label="Admin pages" data-admin-nav className="adm-nav hidden md:sticky md:top-20 md:block md:w-48 md:shrink-0">
            <ul className="flex flex-col gap-0.5">
              {ADMIN_PAGES.map((p) => (
                <li key={p.id}>
                  <Link to={p.path} aria-current={page?.id === p.id ? "page" : undefined}>{p.label}</Link>
                </li>
              ))}
            </ul>
            {links.length > 0 && (
              <>
                <div className="adm-group mt-4">External</div>
                <ul className="mt-1 flex flex-col gap-0.5">
                  {links.map((l) => (
                    <li key={l.href}>
                      <a href={l.href} target="_blank" rel="noopener noreferrer">{l.label} ↗</a>
                    </li>
                  ))}
                </ul>
              </>
            )}
          </nav>
        )}
        <main data-app-main className="min-w-0 flex-1 space-y-4">
          {nav && page && page.tabs.length > 1 && (
            <nav aria-label={`${page.label} tabs`} data-admin-tabs className="adm-tabs">
              {page.tabs.map((t) => (
                <Link key={t.id} to={t.path} aria-current={section === t.id ? "page" : undefined}>{t.label}</Link>
              ))}
            </nav>
          )}
          {children}
        </main>
      </div>
      {nav && <PhoneBar current={page?.id ?? null} links={links} />}
    </div>
  );
}

// Below 768 px the sidebar becomes a bottom bar: the first four pages and More (the rest, and the external links), so
// nothing is cut off and the page's status line is the first thing on screen.
function PhoneBar({ current, links }: { current: AdminPageId | null; links: AdminExternalLink[] }) {
  const [open, setOpen] = useState(false);
  const { pathname } = useLocation();
  const ref = useRef<HTMLDivElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  // A pointer press inside the bar is under way: the blur it causes is a click's, not focus leaving.
  const pressing = useRef(false);
  useEffect(() => {
    // The blur a press causes comes at pointerdown/mousedown, before pointerup, so the press can end at pointerup.
    // Listened for always: the press that opens the menu ends before the menu is open.
    // A press that drags out of the page may never send pointerup: drag and leaving the window end it too.
    const up = () => (pressing.current = false);
    const ends = ["pointerup", "pointercancel", "dragstart", "dragend"] as const;
    for (const t of ends) document.addEventListener(t, up);
    window.addEventListener("blur", up);
    return () => {
      for (const t of ends) document.removeEventListener(t, up);
      window.removeEventListener("blur", up);
    };
  }, []);
  useEffect(() => setOpen(false), [pathname]);
  useEffect(() => {
    if (!open) return;
    // Escape closes it and puts focus back on More; a click outside closes it where the click went.
    const key = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      setOpen(false);
      button.current?.focus();
    };
    const click = (e: MouseEvent) => {
      if (!ref.current?.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("mousedown", click);
    document.addEventListener("keydown", key);
    return () => {
      document.removeEventListener("mousedown", click);
      document.removeEventListener("keydown", key);
    };
  }, [open]);
  const bar = ADMIN_PAGES.filter((p) => PHONE_BAR.includes(p.id));
  const more = ADMIN_PAGES.filter((p) => !PHONE_BAR.includes(p.id));
  const inMore = more.some((p) => p.id === current);
  return (
    <nav aria-label="Admin pages" data-admin-phone-bar className="adm-phonebar md:hidden">
      <div
        ref={ref}
        className="relative mx-auto grid max-w-md grid-cols-5"
        onPointerDown={() => (pressing.current = true)}
        // Tabbing out of the bar (to the page, or out of the document) closes the menu. Not during a pointer press in
        // the bar: WebKit doesn't focus a clicked link, so the blur has no relatedTarget, and closing then would
        // unmount the link before its click lands. Presses outside are handled by mousedown above.
        onBlur={(e) => {
          if (!open || pressing.current) return;
          if (!ref.current?.contains(e.relatedTarget as Node | null)) setOpen(false);
        }}
      >
        {bar.map((p) => (
          <Link key={p.id} to={p.path} aria-current={current === p.id ? "page" : undefined}>{p.label}</Link>
        ))}
        <button ref={button} type="button" aria-expanded={open} aria-controls="adm-more" data-current={inMore ? "" : undefined} onClick={() => setOpen((o) => !o)}>
          More
        </button>
        {open && (
          <ul id="adm-more" className="adm-more">
            {more.map((p) => (
              <li key={p.id}>
                <Link to={p.path} aria-current={current === p.id ? "page" : undefined}>{p.label}</Link>
              </li>
            ))}
            {links.map((l) => (
              <li key={l.href}>
                <a href={l.href} target="_blank" rel="noopener noreferrer">{l.label} ↗</a>
              </li>
            ))}
          </ul>
        )}
      </div>
    </nav>
  );
}

// The failover state on every page of the admin host (where /dr lives), as the /dr page reports it; it opens /dr.
// Loading, an error or a stale status read as "?", never as normal.
const CHIP = { ok: "normal", bad: "needs attention", unknown: "?" } as const;
function FailoverChip() {
  const q = useQuery({ queryKey: ["admin", "dr-status"], queryFn: ({ signal }) => fetchDRStatus(signal), refetchInterval: 30_000, retry: 0 });
  const b = q.isLoading ? null : drBadge(q.data ?? null);
  const tone = b?.tone ?? "unknown";
  return (
    <a href="/dr" target="_blank" rel="noopener noreferrer" data-failover-chip={tone} className="adm-chip" title={b ? [b.text, b.problem].filter(Boolean).join(": ") : "Failover status"}>
      <span className={`adm-tone-${tone === "bad" ? "bad" : tone === "ok" ? "ok" : "unknown"}`}>●</span>
      Failover: {b ? CHIP[tone] : "…"} ↗
    </a>
  );
}
