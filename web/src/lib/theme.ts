// Theme: Dark (the default) / Light / Auto (stored as "system"), inside the signed-in app and
// on the public pages that follow the device theme. Anywhere else the
// attribute is never set, so the page stays dark.

import { useCallback, useEffect, useState } from "react";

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

// The user's choice, per device. Dark is the default (no stored value, junk, or blocked storage); System follows
// prefers-color-scheme and is stored as "system", so it is told apart from the default.
export type ThemeChoice = "system" | "light" | "dark";
export const THEME_KEY = "rivolt.theme";
const CHANGE_EVENT = "rivolt:theme-choice";

export function readThemeChoice(): ThemeChoice {
  try {
    const v = window.localStorage.getItem(THEME_KEY);
    return v === "light" || v === "system" ? v : "dark";
  } catch {
    return "dark";
  }
}

export function writeThemeChoice(c: ThemeChoice) {
  try {
    window.localStorage.setItem(THEME_KEY, c);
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
export function useThemeChoice(): [ThemeChoice, (c: ThemeChoice) => void] {
  const [choice, setChoice] = useState<ThemeChoice>(() => readThemeChoice());
  useEffect(() => {
    const on = (e: Event) => setChoice((e as CustomEvent<ThemeChoice>).detail ?? readThemeChoice());
    window.addEventListener(CHANGE_EVENT, on);
    return () => window.removeEventListener(CHANGE_EVENT, on);
  }, []);
  const set = useCallback((c: ThemeChoice) => writeThemeChoice(c), []);
  return [choice, set];
}

// useSystemTheme applies the theme: the stored choice, following the OS
// only while the choice is System. Not enabled: never set.
export function useSystemTheme(enabled: boolean) {
  const [choice] = useThemeChoice();
  useEffect(() => {
    if (!enabled || typeof window === "undefined" || !window.matchMedia) return;
    const mq = window.matchMedia("(prefers-color-scheme: light)");
    const sync = () => applyTheme(resolveLight(choice, mq.matches));
    sync();
    if (choice === "system") mq.addEventListener("change", sync);
    return () => {
      mq.removeEventListener("change", sync);
      applyTheme(false);
    };
  }, [enabled, choice]);
}
