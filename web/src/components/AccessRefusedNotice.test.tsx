import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import AccessRefusedNotice, { accessRefused, REFUSED_NOTICE_TEXT } from "./AccessRefusedNotice";
import nowRefused from "../../../ios/RivoltTests/Fixtures/now_v1_refused.json";
import nowV1 from "../../../ios/RivoltTests/Fixtures/now_v1.json";

describe("accessRefused", () => {
  it("is true only for access: refused", () => {
    expect(accessRefused({ access: "refused" })).toBe(true);
    expect(accessRefused({})).toBe(false);
    expect(accessRefused(null)).toBe(false);
    expect(accessRefused(undefined)).toBe(false);
  });
  it("reads the shared fixture the iPhone decodes", () => {
    expect(accessRefused(nowRefused as { access?: "refused" })).toBe(true);
    expect(accessRefused(nowV1 as { access?: "refused" })).toBe(false);
  });
});

describe("AccessRefusedNotice", () => {
  afterEach(cleanup);
  it("says what is wrong, what to check and where to go", () => {
    render(
      <MemoryRouter>
        <AccessRefusedNotice />
      </MemoryRouter>,
    );
    const note = screen.getByTestId("access-refused");
    expect(note).toHaveTextContent(REFUSED_NOTICE_TEXT);
    expect(note).toHaveTextContent("new drives and charges aren't being recorded");
    const link = screen.getByRole("link", { name: "Open Settings" });
    expect(link).toHaveAttribute("href", "/settings?tab=account");
  });
});
