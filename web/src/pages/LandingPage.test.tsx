import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

const cfg = { features: { landingEnabled: true, demoEnabled: false, signupEnabled: true } };
vi.mock("../lib/config", () => ({ getConfig: () => cfg }));

import LandingPage from "./LandingPage";

function renderPage() {
  return render(
    <MemoryRouter>
      <LandingPage />
    </MemoryRouter>,
  );
}

function onHost(hostname: string, fn: () => void) {
  const orig = window.location;
  Object.defineProperty(window, "location", { value: { ...orig, hostname, search: "" }, configurable: true });
  try {
    fn();
  } finally {
    Object.defineProperty(window, "location", { value: orig, configurable: true });
  }
}

// The approved wording of the first pricing card, word for word.
const TRIAL_CARD =
  "The demo is free: a sample truck with generated data, no account and no Rivian sign-in. Add your own truck and Rivolt Pro is yours for 30 days, with no card; the 30 days start when you connect it. Then a 7-day grace period, and recording pauses until you subscribe. Nothing is deleted, and exporting everything Rivolt holds and deleting your account are free, always."

describe("LandingPage", () => {
  afterEach(() => cleanup());

  it("leads with the trip planner", () => {
    renderPage();
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Plan the trip. Charging included.");
    expect(screen.getByRole("heading", { name: "The route, the stops, the bill." })).toBeTruthy();
  });

  it("offers the iPhone app with Apple's App Store badge", () => {
    renderPage();
    expect(screen.getByRole("heading", { name: "The iPhone app is here." })).toBeTruthy();
    const link = screen.getByRole("img", { name: "Download on the App Store" }).closest("a");
    expect(link).toHaveAttribute("href", "https://apps.apple.com/us/app/rivolt/id6825161352");
    expect(link).toHaveAttribute("rel", "noopener");
    expect(link).not.toHaveAttribute("target");
    expect(screen.getByText(/Apple and the Apple logo are trademarks of Apple Inc\./)).toBeTruthy();
  });

  it("hides the demo links on a self-host without the demo, and always offers connect", () => {
    renderPage();
    expect(screen.queryByRole("link", { name: /demo|sample trip/i })).toBeNull();
    expect(screen.getAllByRole("link", { name: "Connect your Rivian" })[0]).toHaveAttribute("href", "/signup");
  });

  it("opens the in-app demo planner when the install has the demo on", () => {
    cfg.features.demoEnabled = true;
    try {
      renderPage();
      for (const a of screen.getAllByRole("link", { name: "Plan a sample trip" })) expect(a).toHaveAttribute("href", "/demo/trips/plan?preset=7041ba4f-947f-50d3-882d-e5f5f9d08b82");
      expect(screen.getByRole("link", { name: "Try the demo" })).toHaveAttribute("href", "/demo");
    } finally {
      cfg.features.demoEnabled = false;
    }
  });

  it("links the public demo host on rivolt.dev", () => {
    onHost("rivolt.dev", () => {
      renderPage();
      expect(screen.getAllByRole("link", { name: "Plan a sample trip" })[0]).toHaveAttribute("href", "https://demo.rivolt.dev/demo/trips/plan?preset=7041ba4f-947f-50d3-882d-e5f5f9d08b82");
      expect(screen.getByRole("link", { name: "Try the demo" })).toHaveAttribute("href", "https://demo.rivolt.dev/demo");
      expect(screen.getByText(/ZeroDowntime LLC/)).toBeTruthy();
    });
  });

  it("points connect at /login when signup is closed", () => {
    cfg.features.signupEnabled = false;
    try {
      renderPage();
      expect(screen.queryByRole("link", { name: "Connect your Rivian" })).toBeNull();
      for (const a of screen.getAllByRole("link", { name: "Sign in" })) expect(a).toHaveAttribute("href", "/login");
    } finally {
      cfg.features.signupEnabled = true;
    }
  });

  it("keeps every footer link", () => {
    renderPage();
    const want: [string, string][] = [
      ["GitHub", "https://github.com/apohor/rivolt"],
      ["Privacy", "/privacy"],
      ["Terms", "/terms"],
      ["Support", "/support"],
      ["Is it safe to connect?", "/safe-to-connect"],
      ["Moving from ElectraFi", "/moving-from-electrafi"],
      ["Lease calculator", "/lease-calculator"],
    ];
    for (const [name, href] of want) expect(screen.getByRole("link", { name })).toHaveAttribute("href", href);
  });

  it("shows the sample trip at rest, labelled as a sample", () => {
    renderPage();
    expect(screen.getByText("Sample trip")).toBeTruthy();
    expect(screen.getByText("Arrives 12:04 PM after 264 miles with 30% battery; charging $13.64.")).toBeTruthy();
  });

  it("stays inside the allowed claims", () => {
    const { container } = renderPage();
    const text = container.textContent ?? "";
    // Exact approved pricing and plan phrases from the Pro launch copy. Removed
    // longest first, so no broad pattern can hide an unapproved claim.
    const approved = [
      "Demo, trial and Pro",
      "Demo and 30-day trial",
      TRIAL_CARD,
      "30 days of Pro on your truck, no card; then Rivolt Pro is",
      "The demo is free.",
      "What is free, what Pro costs, what happens if you stop",
      "Self-hosting is complete and free.",
      "$3.99 a month or $34.99 a year",
    ].sort((a, b) => b.length - a.length);
    // No free recording tier is offered to new visitors: no bare "Free" plan heading.
    expect(screen.queryByRole("heading", { name: "Free" })).toBeNull();
    const unapproved = approved.reduce((t, phrase) => t.split(phrase).join(""), text);
    expect(unapproved).not.toMatch(/real-?time|battery-friendly/i);
    expect(unapproved).not.toMatch(/rivian'?s app (doesn|does not|shows|has no)/i);
    expect(unapproved).not.toMatch(/free|beta|trial|\/mo\b|per month/i);
    expect(text).toMatch(/not affiliated with, endorsed by or sponsored by Rivian/);
    expect(text).toContain("30 days of Pro on your truck, no card; then Rivolt Pro is $3.99 a month or $34.99 a year. The demo is free.");
    // The only dollar figure is the sample trip's charging cost.
    expect(unapproved.match(/\$\d+(\.\d+)?/g)?.every((m) => m === "$13.64")).toBe(true);
  });

  it("loads nothing third-party", () => {
    const { container } = renderPage();
    for (const el of container.querySelectorAll("[src],link[href],script")) {
      expect(el.getAttribute("src") ?? "").not.toMatch(/^https?:/);
    }
  });
});
