import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import AppLayout from "./AppLayout";
import { stubFetchRoutes } from "../test/fetchRoutes";
import freeFixture from "../../../ios/RivoltTests/Fixtures/me_plan_free.json";

function renderLayout(path = "/") {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route element={<AppLayout />}>
            <Route index element={<div>home page</div>} />
            <Route path="drives" element={<div>drives page</div>} />
            <Route path="settings" element={<div>settings page</div>} />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const common = {
  "/api/health": { body: { ok: true, version: "test" } },
  "/api/settings/rivian": { body: { enabled: true, authenticated: true } },
  "/api/auth/me": { body: { user_id: "u1", username: "owner", role: "user", onboarding_completed: true } },
};

describe("AppLayout", () => {
  beforeEach(() => {
    Object.defineProperty(window, "location", {
      value: { pathname: "/", search: "", assign: vi.fn() },
      writable: true,
    });
  });
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  it("tab-bar shell with Money, and a Truck sub-nav on /settings", async () => {
    const fetch = stubFetchRoutes(common);
    renderLayout("/settings");
    await screen.findByRole("navigation", { name: "Truck sections" });
    expect(screen.getByText("settings page")).toBeInTheDocument();
    const navs = screen.getAllByRole("navigation", { name: "Primary" });
    // Rail (desktop) + bottom bar (mobile); CSS decides which shows.
    expect(navs).toHaveLength(2);
    for (const nav of navs) {
      expect(within(nav).getByRole("link", { name: /Money/ })).toHaveAttribute("href", "/money");
      expect(within(nav).getByRole("link", { name: /Truck/ })).toHaveAttribute("aria-current", "page");
    }
    const sub = screen.getByRole("navigation", { name: "Truck sections" });
    expect(within(sub).getByRole("link", { name: "Settings" })).toHaveAttribute("href", "/settings");
    // Settings is one tap from every screen: a 44 px header button, active on /settings, on top of the Truck sub-link.
    const header = screen.getByRole("banner");
    const button = within(header).getByRole("link", { name: "Settings" });
    expect(button).toHaveAttribute("href", "/settings");
    expect(button).toHaveAttribute("aria-current", "page");
    expect(button.className).toContain("h-11");
    expect(button.className).toContain("w-11");
    // The header carries no connection pill or Sign out in the shell.
    expect(screen.queryByRole("button", { name: "Sign out" })).toBeNull();
    // No flag to ask for any more.
    expect(fetch.mock.calls.some(([u]) => String(u).startsWith("/api/ledger/enabled"))).toBe(false);
  });

  // The Pro-only model: a paused account is shown the paused view in place of its pages; Settings stays; no plan_phase changes nothing.
  describe("paused account", () => {
    const paused = { ...freeFixture, plan_phase: "paused", recording_paused: true };
    const routes = (me: Record<string, unknown>) => ({ ...common, "/api/auth/me": { body: me }, "/api/settings/rivian": { body: { enabled: true, authenticated: false, needs_reauth: true } } });

    it("shows the paused view on a data page, with no reconnect banner", async () => {
      // Positive control: the same Rivian status on an account that is not paused shows the reconnect banner.
      stubFetchRoutes(routes(freeFixture));
      const control = renderLayout("/drives");
      expect(await screen.findByText(/Reconnect to keep recording/)).toBeInTheDocument();
      control.unmount();
      cleanup();
      stubFetchRoutes(routes(paused));
      renderLayout("/drives");
      expect(await screen.findByRole("heading", { name: "Recording is paused" })).toBeInTheDocument();
      await new Promise((r) => setTimeout(r, 200)); // long enough for the status the control above showed within a tick

      expect(screen.queryByText("drives page")).toBeNull();
      expect(screen.queryByText(/Reconnect to keep recording/)).toBeNull();
    });

    it("keeps Settings, with the paused banner", async () => {
      stubFetchRoutes(routes(paused));
      renderLayout("/settings");
      expect(await screen.findByText("settings page")).toBeInTheDocument();
      expect(await screen.findByText(/Recording is paused\. Your history is kept/)).toBeInTheDocument();
      expect(screen.queryByRole("heading", { name: "Recording is paused" })).toBeNull();
    });

    it("changes nothing without plan_phase", async () => {
      stubFetchRoutes(routes(freeFixture));
      renderLayout("/drives");
      expect(await screen.findByText("drives page")).toBeInTheDocument();
      expect(screen.queryByRole("heading", { name: "Recording is paused" })).toBeNull();
    });

    it("is not applied while an operator views as the account", async () => {
      window.sessionStorage.setItem("rivolt.impersonate", JSON.stringify({ id: "u2", email: "x@example.com" }));
      try {
        stubFetchRoutes(routes(paused));
        renderLayout("/drives");
        expect(await screen.findByText("drives page")).toBeInTheDocument();
      } finally {
        window.sessionStorage.removeItem("rivolt.impersonate");
      }
    });
  });
});
