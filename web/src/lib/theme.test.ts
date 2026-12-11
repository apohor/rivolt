import { describe, expect, it } from "vitest";
import { applyTheme } from "./theme";

describe("applyTheme", () => {
  it("sets and clears data-theme", () => {
    const el = document.createElement("html");
    applyTheme(true, el);
    expect(el.getAttribute("data-theme")).toBe("light");
    applyTheme(false, el);
    expect(el.hasAttribute("data-theme")).toBe(false);
  });
});

import { APP_SEEN_KEY, rememberAppSeen } from "./theme";

describe("rememberAppSeen", () => {
  it("marks the device for theme-init.js and leaves the theme alone", () => {
    window.localStorage.removeItem(APP_SEEN_KEY);
    document.documentElement.setAttribute("data-theme", "light");
    rememberAppSeen();
    expect(window.localStorage.getItem(APP_SEEN_KEY)).toBe("1");
    expect(document.documentElement.getAttribute("data-theme")).toBe("light");
  });
});

import { afterEach, beforeEach, vi } from "vitest";
import { readThemeChoice, resolveLight, THEME_KEY, writeThemeChoice } from "./theme";

describe("theme choice", () => {
  beforeEach(() => window.localStorage.clear());

  it("defaults to System and persists Light and Dark", () => {
    expect(readThemeChoice()).toBe("system");
    writeThemeChoice("light");
    expect(window.localStorage.getItem(THEME_KEY)).toBe("light");
    expect(readThemeChoice()).toBe("light");
    writeThemeChoice("dark");
    expect(readThemeChoice()).toBe("dark");
    writeThemeChoice("system");
    expect(window.localStorage.getItem(THEME_KEY)).toBeNull();
  });
  it("falls back to System when storage is blocked", () => {
    const spy = vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    expect(readThemeChoice()).toBe("system");
    spy.mockRestore();
  });
  it("ignores junk values", () => {
    window.localStorage.setItem(THEME_KEY, "sepia");
    expect(readThemeChoice()).toBe("system");
  });
  it("resolves each mode against the OS preference", () => {
    expect(resolveLight("light", false)).toBe(true);
    expect(resolveLight("dark", true)).toBe(false);
    expect(resolveLight("system", true)).toBe(true);
    expect(resolveLight("system", false)).toBe(false);
  });
});

import { originOf, revealRadius, runThemeSwitch } from "./theme";

describe("circular reveal", () => {
  const mm = (reduced: boolean) =>
    vi.stubGlobal("matchMedia", (q: string) => ({ matches: reduced && q.includes("reduced-motion"), addEventListener() {}, removeEventListener() {} }));
  afterEach(() => {
    vi.unstubAllGlobals();
    delete (document as unknown as Record<string, unknown>).startViewTransition;
  });

  it("radius reaches the farthest corner", () => {
    expect(revealRadius({ x: 0, y: 0 }, 300, 400)).toBe(500);
    expect(revealRadius({ x: 300, y: 400 }, 300, 400)).toBe(500);
  });

  it("origin is the centre of the control", () => {
    const el = document.createElement("button");
    el.getBoundingClientRect = () => ({ left: 10, top: 20, width: 30, height: 40 }) as DOMRect;
    expect(originOf(el)).toEqual({ x: 25, y: 40 });
    expect(originOf(null)).toBeUndefined();
  });

  it("switches instantly without the API", () => {
    mm(false);
    const change = vi.fn();
    runThemeSwitch(change, { x: 1, y: 1 });
    expect(change).toHaveBeenCalledOnce();
  });

  it("switches instantly with Reduce Motion even when supported", () => {
    mm(true);
    const start = vi.fn();
    (document as unknown as Record<string, unknown>).startViewTransition = start;
    const change = vi.fn();
    runThemeSwitch(change, { x: 1, y: 1 });
    expect(start).not.toHaveBeenCalled();
    expect(change).toHaveBeenCalledOnce();
  });

  it("uses a view transition when supported and motion is allowed", () => {
    mm(false);
    const change = vi.fn();
    const start = vi.fn((cb: () => void) => {
      cb();
      return { ready: Promise.resolve(), finished: Promise.resolve() };
    });
    (document as unknown as Record<string, unknown>).startViewTransition = start;
    runThemeSwitch(change, { x: 1, y: 1 });
    expect(start).toHaveBeenCalledOnce();
    expect(change).toHaveBeenCalledOnce();
  });

  it("falls back to instant when no origin (keyboard-less programmatic change)", () => {
    mm(false);
    const start = vi.fn();
    (document as unknown as Record<string, unknown>).startViewTransition = start;
    const change = vi.fn();
    runThemeSwitch(change);
    expect(start).not.toHaveBeenCalled();
    expect(change).toHaveBeenCalledOnce();
  });
});
