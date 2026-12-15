import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { PlanCard } from "./PlanCard";
import { PlanNotice } from "./PlanNotice";
import { PausedView } from "./PausedView";
import { RivianAccountPanel } from "./RivianAccountPanel";
import freeFixture from "../../../ios/RivoltTests/Fixtures/me_plan_free.json";
import { stubFetchRoutes } from "../test/fetchRoutes";
import { planDate, planState } from "../lib/plan";
import { pausedBanner, planCardCopy, trialBanner, trialGraceBanner, firstCharge } from "../lib/proCopy";

// The Pro-only model's states (docs/PRO_ONLY_MODEL.md sections 5 and 6): trial, grace, paused, and the grandfathered free account, which is
// unchanged. The fields are the server's additive ones on /api/auth/me.
const base = { ...freeFixture, history_days: 180, history_months: 6 };
const inDays = (n: number) => new Date(Date.now() + n * 86_400_000).toISOString();
const trial = (n: number | null) => ({ ...base, plan: "pro", plan_source: "trial", plan_phase: "trial", plan_trial_ends: n === null ? null : inDays(n) });
const grace = (from: string) => ({ ...base, plan: "pro", plan_source: from, plan_phase: "grace", plan_trial_grace_ends: inDays(5), plan_ended_at: inDays(-2) });
const paused = { ...base, plan: "free", plan_phase: "paused", recording_paused: true, plan_ended_at: inDays(-9) };
const grandfathered = { ...base, plan: "free", plan_phase: "free" };

function renderWith(me: Record<string, unknown>, ui: React.ReactNode) {
  stubFetchRoutes({ "/api/auth/me": { body: me } });
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("planState under the Pro-only model", () => {
  it("reads the phases", () => {
    expect(planState(trial(20))).toMatchObject({ kind: "trial" });
    expect(planState(trial(null))).toMatchObject({ kind: "trial", endsOn: null });
    expect(planState(grace("trial"))).toMatchObject({ kind: "grace", from: "trial" });
    expect(planState(grace("founding"))).toMatchObject({ kind: "grace", from: "founding" });
    expect(planState(grace("stripe"))).toMatchObject({ kind: "grace", from: "paid" });
    expect(planState(grace("apple"))).toMatchObject({ kind: "grace", from: "paid" });
    expect(planState(paused)).toMatchObject({ kind: "paused" });
    expect(planState(grandfathered)).toMatchObject({ kind: "free" });
  });
  it("is unchanged when the server sends no phase", () => {
    expect(planState({ ...base, plan: "free" })).toMatchObject({ kind: "free" });
    expect(planState({ ...base, plan: "pro", plan_source: "stripe" })).toMatchObject({ kind: "pro" });
  });
});

describe("the banners", () => {
  it("shows the trial banner only in the last 7 days", () => {
    expect(trialBanner(planState(trial(20)))).toBeNull();
    expect(trialBanner(planState(trial(null)))).toBeNull();
    expect(trialBanner(planState(trial(3)))).toMatch(/Your Pro trial ends in \d days?\. Subscribe to keep recording your truck\./);
  });
  it("names the grace end and what ended, and that nothing is deleted", () => {
    expect(trialGraceBanner(planState(grace("trial")))).toMatch(/^Your trial has ended\. Recording stops on .+ unless you subscribe\. Nothing is deleted\.$/);
    expect(trialGraceBanner(planState(grace("founding")))).toMatch(/^Your free year has ended\./);
    // After a subscription ends (cancelled, an Apple expiry, or a failed payment past its own grace) the account gets the same grace.
    for (const src of ["stripe", "apple"]) {
      const g = { ...grace(src), plan_trial_grace_ends: "2027-01-12T03:00:00Z" };
      expect(trialGraceBanner(planState(g))).toBe(`Your subscription has ended. Recording stops on ${planDate("2027-01-12")} unless you subscribe. Nothing is deleted.`);
      expect(planCardCopy(planState(g))?.title).toBe("Your subscription has ended");
    }
  });
  it("says recording is paused and that history is kept", () => {
    expect(pausedBanner(planState(paused))).toBe("Recording is paused. Your history is kept; subscribe and recording resumes and everything shows again.");
  });
  it("shows the UTC date of a grace end and says today on the last trial day", () => {
    const g = { ...grace("trial"), plan_trial_grace_ends: "2027-01-12T03:00:00Z" };
    expect((planState(g) as { endsOn: string }).endsOn).toBe("2027-01-12");
    const now = new Date("2027-01-10T08:00:00Z"); // a fixed clock: the real one would put the end on the next UTC date late in the day
    const soon = "2027-01-10T18:00:00Z";
    expect(trialBanner(planState({ ...trial(1), plan_trial_ends: soon }), now)).toMatch(/ends today\./);
    expect(trialBanner(planState({ ...trial(1), plan_trial_ends: "2027-01-11T18:00:00Z" }), now)).toMatch(/ends in 1 day\./);
  });
  it("bills at the trial's end when subscribing during a trial", () => {
    expect(firstCharge(planState(trial(10)))).toMatch(/^on /);
    expect(firstCharge(planState(trial(null)))).toBe("today");
  });
});

describe("PlanCard and PlanNotice", () => {
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    window.localStorage.clear();
  });

  it("trial: days left on the card, no banner while more than 7 days remain", async () => {
    const { container } = renderWith(trial(20), <><PlanCard /><PlanNotice /></>);
    expect(await screen.findByText(/Rivolt Pro trial: \d+ days left/)).toBeInTheDocument();
    expect(container.querySelector("[data-plan-notice]")).toBeNull();
  });

  it("trial not started: the card says it starts at the first truck", async () => {
    renderWith(trial(null), <PlanCard />);
    expect(await screen.findByText(/Your 30 days start when you connect your Rivian vehicle/)).toBeInTheDocument();
  });

  it("trial in its last week: banner", async () => {
    renderWith(trial(2), <PlanNotice />);
    expect(await screen.findByText(/Your Pro trial ends in/)).toBeInTheDocument();
  });

  it("grace: a banner that cannot be dismissed, and the Subscribe button opens the sheet", async () => {
    renderWith(grace("trial"), <PlanNotice />);
    expect(await screen.findByText(/Your trial has ended\. Recording stops on/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Dismiss|Not now/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Subscribe" }));
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });

  it("paused: the card names the pause and what is kept", async () => {
    renderWith(paused, <PlanCard />);
    expect(await screen.findByText("Recording is paused")).toBeInTheDocument();
    expect(screen.getByText(/Your history is kept\. Subscribe and recording resumes/)).toBeInTheDocument();
  });

  it("a grandfathered free account sees today's free card and no banner", async () => {
    const { container } = renderWith(grandfathered, <><PlanCard /><PlanNotice /></>);
    expect(await screen.findByText(/Recording, alerts, the last 6 months and the full export, always\./)).toBeInTheDocument();
    expect(container.querySelector("[data-plan-notice]")).toBeNull();
  });
});

describe("PausedView shared links", () => {
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });
  const link = { id: "11111111-1111-4111-8111-111111111111", saved_trip_id: "22222222-2222-4222-8222-222222222222", title: "Weekend trip", created_at: "2026-12-01T00:00:00Z", expires_at: null, revoked_at: null };
  const renderPaused = () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    return render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <PausedView state={{ kind: "paused", endedOn: null }} />
        </MemoryRouter>
      </QueryClientProvider>,
    );
  };
  it("lists the live links and turns one off", async () => {
    const fetch = stubFetchRoutes({ "/api/trips/shares": { body: { links: [link] } } });
    renderPaused();
    expect(await screen.findByText("Weekend trip")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
    await screen.findByText("Weekend trip");
    expect(fetch.mock.calls.some(([u, init]) => String(u) === `/api/trips/shares/${link.id}` && (init as RequestInit | undefined)?.method === "DELETE")).toBe(true);
  });
  it("shows nothing when there are no links", async () => {
    const { container } = (stubFetchRoutes({ "/api/trips/shares": { body: { links: [] } } }), renderPaused());
    await new Promise((r) => setTimeout(r, 50));
    expect(container.querySelector("[data-shared-links]")).toBeNull();
  });
});

describe("PausedView", () => {
  afterEach(cleanup);
  it("is never blank: what happened, subscribe, the demo and the export", () => {
    stubFetchRoutes({ "/api/trips/shares": { body: { links: [] } } });
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <PausedView state={{ kind: "paused", endedOn: null }} />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(screen.getByRole("heading", { name: "Recording is paused" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Subscribe" })).toBeInTheDocument();
    // The title is not repeated as the first words of the body.
    expect(screen.getAllByText(/Recording is paused/)).toHaveLength(1);
    expect(screen.getByRole("link", { name: "See the demo" })).toHaveAttribute("href", "/demo");
    expect(screen.getByRole("link", { name: "Export everything" })).toHaveAttribute("href", "/settings#export");
  });
});

describe("Settings > Rivian account", () => {
  afterEach(cleanup);
  const status = { enabled: true, authenticated: false, mfa_pending: false };
  function renderPanel(me: Record<string, unknown>) {
    stubFetchRoutes({ "/api/auth/me": { body: me }, "/api/settings/rivian": { body: status } });
    return render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter>
          <RivianAccountPanel />
        </MemoryRouter>
      </QueryClientProvider>,
    );
  }
  it("a paused account is offered the subscription, not the sign-in form", async () => {
    const { container } = renderPanel(paused);
    expect(await screen.findByText(/Subscribe to connect your Rivian account/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Subscribe" })).toBeInTheDocument();
    expect(container.querySelector("input[type=password]")).toBeNull();
  });
  it("a grandfathered free account still gets the sign-in form", async () => {
    const { container } = renderPanel(grandfathered);
    expect(await screen.findByText(/We recommend a dedicated driver account/)).toBeInTheDocument();
    expect(container.querySelector("input[type=password]")).not.toBeNull();
    expect(screen.queryByText(/Subscribe to connect/)).toBeNull();
  });
});
