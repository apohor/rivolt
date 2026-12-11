import { afterEach, describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { Card } from "./ui";
import { ProNote, ProTag } from "./ProTag";

const at = (path: string) => window.history.pushState({}, "", path);
afterEach(() => at("/"));

describe("ProTag in the demo only", () => {
  it("shows the tag and the note under /demo", () => {
    at("/demo/truck");
    render(<><ProTag /><ProNote /></>);
    expect(screen.getAllByText("Pro")).toHaveLength(2);
    expect(screen.getByText("Part of Pro")).toBeTruthy();
  });
  it("renders nothing in the signed-in app, Pro account or free", () => {
    at("/truck");
    const { container } = render(<><ProTag /><ProNote /></>);
    expect(container.querySelector("[data-pro-tag]")).toBeNull();
    expect(container.querySelector("[data-pro-note]")).toBeNull();
  });
  it("marks a Pro card's title in the demo, and leaves a free card and the app untouched", () => {
    at("/demo/truck");
    const { container, rerender } = render(<Card title="Trends" pro>x</Card>);
    expect(container.querySelectorAll("[data-pro-tag]")).toHaveLength(1);
    rerender(<Card title="Trends">x</Card>);
    expect(container.querySelector("[data-pro-tag]")).toBeNull();
    at("/truck");
    rerender(<Card title="Trends" pro>x</Card>);
    expect(container.querySelector("[data-pro-tag]")).toBeNull();
    expect(screen.getByRole("heading", { name: "Trends" })).toBeTruthy();
  });
  it("has no price, buy or upgrade control", () => {
    at("/demo");
    const { container } = render(<ProNote />);
    expect(container.querySelector("button, a")).toBeNull();
    expect(container.textContent).not.toMatch(/\$|subscribe|upgrade|buy/i);
  });
});
