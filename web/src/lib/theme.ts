// Theme: Auto (stored as "system", default) / Light / Dark, inside the signed-in app and
// on the public pages that follow the device theme. Anywhere else the
// attribute is never set, so the page stays dark.

import { useCallback, useEffect, useState } from "react";
import { useAdminOnly } from "./config";

// The signed-in app applies the theme after first paint, which would flash
// dark -> light on every load. The app marks this device once it has shown
// the app, and theme-init.js applies the theme from that mark before React
// mounts. The key keeps its old name so devices that already have it keep
// the early theme. Storage may throw (private windows, blocked site data):
// then the page starts dark.
export const APP_SEEN_KEY = "rivolt.money_tab_enabled";

export function rememberAppSeen() {
  try {
    window.localStorage.setItem(APP_SEEN_KEY, "1");
  } catch {
    /* ignore */
  }
}

const DARK_THEME_COLOR = "#0a0a0a";
const LIGHT_THEME_COLOR = "#fafafa";

export function applyTheme(light: boolean, root: HTMLElement = document.documentElement) {
  if (light) root.setAttribute("data-theme", "light");
  else root.removeAttribute("data-theme");
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta) meta.setAttribute("content", light ? LIGHT_THEME_COLOR : DARK_THEME_COLOR);
}

// The user's choice, per device. System follows prefers-color-scheme.
export type ThemeChoice = "system" | "light" | "dark";
export const THEME_KEY = "rivolt.theme";
const CHANGE_EVENT = "rivolt:theme-choice";

export function readThemeChoice(): ThemeChoice {
  try {
    const v = window.localStorage.getItem(THEME_KEY);
    return v === "light" || v === "dark" ? v : "system";
  } catch {
    return "system";
  }
}

// Where the circle starts: the centre of the control that was used.
export type RevealOrigin = { x: number; y: number };

export function originOf(el: Element | null | undefined): RevealOrigin | undefined {
  if (!el) return undefined;
  const r = el.getBoundingClientRect();
  return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
}

export const REVEAL_MS = 450;

// revealRadius: the circle must reach the farthest corner from the origin.
export function revealRadius(o: RevealOrigin, w: number, h: number): number {
  return Math.hypot(Math.max(o.x, w - o.x), Math.max(o.y, h - o.y));
}

// tapThrough: while the snapshot overlay plays, browsers hit-test every tap to <html>, so a tap on
// the switch would be lost. A tap then ends the animation at once (the new theme is already applied)
// and, if it was a primary press on a theme control, is passed on to that control.
function tapThrough(t: { finished: Promise<void>; skipTransition?: () => void }) {
  const onDown = (e: PointerEvent) => {
    if (e.target !== document.documentElement) return;
    t.skipTransition?.();
    const el = document.elementFromPoint(e.clientX, e.clientY);
    // Only a primary press on a theme control is passed on; any other press just ends the reveal.
    if (!e.isPrimary || e.button !== 0) return;
    el?.closest<HTMLElement>("[data-theme-switch] button, [data-theme-cycle], [data-theme-choice] button")?.click();
  };
  document.addEventListener("pointerdown", onDown, true);
  const off = () => document.removeEventListener("pointerdown", onDown, true);
  t.finished.then(off, off);
}

type ViewTransitionDoc = Document & {
  startViewTransition?: (cb: () => void) => { ready: Promise<void>; finished: Promise<void>; skipTransition?: () => void; updateCallbackDone?: Promise<void> };
};

// runThemeSwitch: run `change` (which flips the theme) inside a circular reveal from `origin`
// with the View Transitions API. Without the API, without an origin, on the admin site or with
// Reduce Motion, `change` simply runs and the switch is instant. A second switch while one is
// playing skips the first to its end state (see tapThrough).
export function runThemeSwitch(change: () => void, origin?: RevealOrigin): Promise<void> {
  const doc = typeof document === "undefined" ? undefined : (document as ViewTransitionDoc);
  const reduced = typeof window !== "undefined" && !!window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
  if (!doc || !doc.startViewTransition || !origin || reduced || themeLocked || isAdminHost(location.hostname)) {
    change();
    return Promise.resolve();
  }
  let t: ReturnType<NonNullable<ViewTransitionDoc["startViewTransition"]>>;
  try {
    t = doc.startViewTransition(change);
  } catch {
    change();
    return Promise.resolve();
  }
  tapThrough(t);
  const r = revealRadius(origin, window.innerWidth, window.innerHeight);
  void t.ready
    .then(() => {
      document.documentElement.animate(
        { clipPath: [`circle(0px at ${origin.x}px ${origin.y}px)`, `circle(${r}px at ${origin.x}px ${origin.y}px)`] },
        { duration: REVEAL_MS, easing: "cubic-bezier(0.22, 1, 0.36, 1)", pseudoElement: "::view-transition-new(root)" },
      );
    })
    .catch(() => {
      /* skipped by a newer switch: the theme is already applied */
    });
  // Resolves once the new theme is applied (the transition has taken its snapshot), not at the end of the animation.
  return t.updateCallbackDone ?? Promise.resolve();
}

// writeThemeChoice returns nothing (callers wrap it in act()); switchThemeChoice resolves once the new theme is applied.
export function writeThemeChoice(c: ThemeChoice, origin?: RevealOrigin): void {
  void switchThemeChoice(c, origin);
}

// Set by useSystemTheme on the admin site (features.admin_only on any hostname): the theme never changes there.
let themeLocked = false;

export function switchThemeChoice(c: ThemeChoice, origin?: RevealOrigin): Promise<void> {
  const apply = () => {
    if (!themeLocked && typeof window !== "undefined" && window.matchMedia && !isAdminHost(location.hostname)) {
      applyTheme(resolveLight(c, window.matchMedia("(prefers-color-scheme: light)").matches));
    }
    store(c);
  };
  return runThemeSwitch(apply, origin);
}

function store(c: ThemeChoice) {
  try {
    if (c === "system") window.localStorage.removeItem(THEME_KEY);
    else window.localStorage.setItem(THEME_KEY, c);
  } catch {
    /* blocked storage: the choice still applies for this session via the event */
  }
  window.dispatchEvent(new CustomEvent(CHANGE_EVENT, { detail: c }));
}

// resolveLight: Light means light, Dark means dark, System follows the OS.
export function resolveLight(choice: ThemeChoice, osPrefersLight: boolean): boolean {
  return choice === "light" ? true : choice === "dark" ? false : osPrefersLight;
}

// useThemeChoice reads and sets the choice; every user of it (the
// Settings control and the applier) stays in sync.
export function useThemeChoice(): [ThemeChoice, (c: ThemeChoice, origin?: RevealOrigin) => Promise<void>] {
  const [choice, setChoice] = useState<ThemeChoice>(() => readThemeChoice());
  useEffect(() => {
    const on = (e: Event) => setChoice((e as CustomEvent<ThemeChoice>).detail ?? readThemeChoice());
    window.addEventListener(CHANGE_EVENT, on);
    return () => window.removeEventListener(CHANGE_EVENT, on);
  }, []);
  const set = useCallback((c: ThemeChoice, origin?: RevealOrigin) => switchThemeChoice(c, origin), []);
  return [choice, set];
}

// The admin site (admin.rivolt.dev, admin-preview.rivolt.dev) is always dark, whatever the device
// setting or the stored choice, and so is everything it shows (view-as pages included). Keep the
// host test in step with public/theme-init.js.
export function isAdminHost(hostname: string): boolean {
  return /^admin(-preview)?\./.test(hostname);
}

// useThemeLocked: the admin site is always dark, so it offers no theme control.
export function useThemeLocked(): boolean {
  const adminOnly = useAdminOnly();
  return adminOnly.only || (typeof location !== "undefined" && isAdminHost(location.hostname));
}

// useSystemTheme applies the theme: the stored choice, following the OS
// only while the choice is System. Not enabled: never set. On the admin site it is never set
// (and an early light is cleared).
export function useSystemTheme(enabled: boolean) {
  const [choice] = useThemeChoice();
  const adminSite = useThemeLocked();
  useEffect(() => {
    if (!enabled || typeof window === "undefined" || !window.matchMedia) return;
    themeLocked = adminSite;
    if (adminSite) {
      applyTheme(false);
      return;
    }
    const mq = window.matchMedia("(prefers-color-scheme: light)");
    const sync = () => applyTheme(resolveLight(choice, mq.matches));
    sync();
    if (choice === "system") mq.addEventListener("change", sync);
    return () => {
      mq.removeEventListener("change", sync);
      applyTheme(false);
    };
  }, [enabled, choice, adminSite]);
}
