import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { ProSheet } from "./ProSheet";
import { PRO, PRO_ONLY, checkoutLabel, consentText, firstCharge, proIncluded } from "../lib/proCopy";
import { planState } from "../lib/plan";
import foundingMe from "../../../ios/RivoltTests/Fixtures/me_plan_founding.json";
import freeMe from "../../../ios/RivoltTests/Fixtures/me_plan_free.json";
import stripeMe from "../../../ios/RivoltTests/Fixtures/me_plan_subscriber.json";
import appleMe from "../../../ios/RivoltTests/Fixtures/me_plan_apple.json";
import lapsedMe from "../../../ios/RivoltTests/Fixtures/me_plan_lapsed.json";

const free = planState(freeMe);

function renderSheet(state: Parameters<typeof ProSheet>[0]["state"]) {
  return render(
    <MemoryRouter>
      <ProSheet from="settings" state={state} onClose={() => {}} />
    </MemoryRouter>,
  );
}

describe("ProSheet", () => {
  it.each([
    ["trial", { kind: "trial", endsOn: "2027-01-10T00:00:00Z", endsDay: "2027-01-10" }],
    ["grace", { kind: "grace", endsOn: "2027-01-17", from: "trial" }],
    ["paused", { kind: "paused", endedOn: "2027-01-17" }],
  ] as const)("%s account: lists recording as Pro and never calls it free or names a free tier", (_n, state) => {
    renderSheet(state as Parameters<typeof ProSheet>[0]["state"]);
    expect(screen.getByText(PRO_ONLY.subtitle)).toBeInTheDocument();
    for (const x of PRO_ONLY.included) expect(screen.getByText(x)).toBeInTheDocument();
    const text = screen.getByRole("dialog").textContent ?? "";
    expect(text).not.toMatch(/free tier|free: \d|on every plan/i);
    expect(text).not.toMatch(/Always free, on every plan/);
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  it("shows the title, the inclusions and both prices before any button, with nothing pre-selected", () => {
    renderSheet(free);
    expect(screen.getByText(PRO.title)).toBeInTheDocument();
    for (const x of proIncluded(undefined)) expect(screen.getByText(x)).toBeInTheDocument();
    expect(screen.getByText("$34.99")).toBeInTheDocument();
    expect(screen.getByText("$3.99")).toBeInTheDocument();
    for (const r of screen.getAllByRole("radio")) expect(r).not.toBeChecked();
    expect(screen.getByRole("button", { name: "Choose a plan" })).toBeDisabled();
    expect(screen.getByText(PRO.notAffiliated)).toBeInTheDocument();
  });

  it("keeps the button off until a plan is chosen and the unticked renewal consent is ticked, and names price, period and the first charge", () => {
    renderSheet(free);
    fireEvent.click(screen.getByLabelText(/Yearly/));
    const box = screen.getByRole("checkbox");
    expect(box).not.toBeChecked();
    const subscribe = screen.getByRole("button", { name: checkoutLabel("year") });
    expect(subscribe).toBeDisabled();
    expect(screen.getByText(new RegExp("renews automatically at \\$34\\.99 a year until I cancel, that the first charge is today"))).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Terms" })).toHaveAttribute("href", "/terms");
    expect(screen.getByRole("link", { name: "Privacy" })).toHaveAttribute("href", "/privacy");
    fireEvent.click(box);
    expect(subscribe).toBeEnabled();
    fireEvent.click(screen.getByLabelText(/Monthly/));
    expect(screen.getByRole("button", { name: checkoutLabel("month") })).toBeDisabled();
    expect(checkoutLabel("month")).toBe("Subscribe: $3.99 a month, renews monthly");
  });

  it("the first charge is today, or when a founding year ends, and the consent line agrees", () => {
    const founding = planState(foundingMe);
    const when = firstCharge(founding);
    expect(when).toMatch(/^on .*2027/);
    expect(consentText("year", founding)).toContain(`the first charge is ${when}`);
    // An operator grant is free Pro too: Stripe starts billing at its end, so the consent line names that date.
    const granted = planState({ ...foundingMe, plan_source: "grant", plan_period_end: "2027-03-04T23:59:59Z", plan_period_end_date: "2027-03-04" });
    expect(firstCharge(granted)).toBe("on March 4, 2027");
    expect(consentText("year", free)).toContain("the first charge is today");
    expect(consentText("month", planState(lapsedMe))).toContain("the first charge is today");
  });

  it("promises no trial anywhere, and points a free account to the demo with plain links", () => {
    const { container } = renderSheet(free);
    expect(container.ownerDocument.body.textContent).not.toMatch(/trial|14 days of Pro|Keep Pro/i);
    const links = Array.from(container.ownerDocument.querySelectorAll("[data-demo-links] a")) as HTMLAnchorElement[];
    expect(links.map((a) => a.href)).toEqual([
      "https://demo.rivolt.dev/demo/trips/plan",
      "https://demo.rivolt.dev/demo/activity",
      "https://demo.rivolt.dev/demo/truck",
    ]);
    for (const a of links) {
      expect(a.getAttribute("href")).not.toContain("?");
      expect(a.rel).toContain("noopener");
    }
  });

  it("says under the Subscribe button that web purchases need a US billing address, and only where one can subscribe", () => {
    const a = renderSheet(free);
    expect(screen.getByText(PRO.usBilling)).toBeInTheDocument();
    expect(screen.getByText(PRO.usBilling).closest("p")?.textContent).toContain("Stop paying and nothing is deleted.");
    a.unmount();
    renderSheet(planState(stripeMe));
    expect(screen.queryByText(PRO.usBilling)).toBeNull();
  });

  it("says plainly that billing isn't available while it is mocked, and charges nothing", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => ({ ok: false, status: 404, headers: { get: () => "text/plain" }, text: async () => "not found" }) as unknown as Response));
    renderSheet(free);
    fireEvent.click(screen.getByLabelText(/Yearly/));
    fireEvent.click(screen.getByRole("checkbox"));
    fireEvent.click(screen.getByRole("button", { name: checkoutLabel("year") }));
    expect(await screen.findByText(PRO.billingUnavailable)).toBeInTheDocument();
  });

  it("offers Manage subscription to a Stripe subscriber and the App Store route to an Apple one, with no Subscribe button", () => {
    const { unmount } = renderSheet(planState(stripeMe));
    expect(screen.getByRole("button", { name: PRO.manageStripe })).toBeInTheDocument();
    expect(screen.getByText(PRO.manageStripeHelp)).toBeInTheDocument();
    expect(screen.queryByRole("radio")).toBeNull();
    unmount();
    renderSheet(planState(appleMe));
    expect(screen.getByText(PRO.manageApple)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: PRO.manageStripe })).toBeNull();
  });

  it("opens Checkout at the URL the server answers", async () => {
    const assign = vi.fn();
    Object.defineProperty(window, "location", { value: { pathname: "/settings", search: "", assign }, writable: true });
    const fetchMock = vi.fn(async (_u: RequestInfo | URL, _i?: RequestInit) => ({ ok: true, status: 200, headers: { get: () => "application/json" }, text: async () => JSON.stringify({ url: "https://checkout.example/x" }) }) as unknown as Response);
    vi.stubGlobal("fetch", fetchMock);
    renderSheet(free);
    fireEvent.click(screen.getByLabelText(/Monthly/));
    fireEvent.click(screen.getByRole("checkbox"));
    fireEvent.click(screen.getByRole("button", { name: checkoutLabel("month") }));
    await waitFor(() => expect(assign).toHaveBeenCalledWith("https://checkout.example/x"));
    // The entry point goes with the interval, for the server's count; nothing else is added.
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({ interval: "month", from: "settings" });
  });
});
