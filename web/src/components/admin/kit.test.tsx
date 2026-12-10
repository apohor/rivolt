import { describe, expect, it } from "vitest";
import { render, screen, within } from "@testing-library/react";
import { HealthRows, MARK, StatusLine } from "./kit";

describe("admin kit", () => {
  it("a status line is a status with its words, detail and action", () => {
    render(<StatusLine tone="warn" text="Rivian calls are failing on one pod" detail="34% errors"><button type="button">Pause</button></StatusLine>);
    const s = screen.getByRole("status");
    expect(s.getAttribute("data-tone")).toBe("warn");
    expect(within(s).getByRole("heading", { name: "Rivian calls are failing on one pod" })).toBeTruthy();
    expect(within(s).getByText("34% errors")).toBeTruthy();
    expect(within(s).getByRole("button", { name: "Pause" })).toBeTruthy();
  });

  it("each health row shows a word mark, never colour alone, and its label is the row header", () => {
    render(
      <HealthRows
        label="Health"
        rows={[
          { id: "rivian", tone: "bad", label: "Rivian", text: "breaker open" },
          { id: "disk", tone: "ok", label: "Database", text: "30% used" },
          { id: "dr", tone: "unknown", label: "Failover", text: "unavailable", mark: "–" },
        ]}
      />,
    );
    const t = screen.getByRole("table", { name: "Health" });
    const rows = within(t).getAllByRole("row");
    expect(rows.map((r) => r.textContent)).toEqual([`${MARK.bad}Rivianbreaker open`, `${MARK.ok}Database30% used`, "–Failoverunavailable"]);
    expect(within(t).getByRole("rowheader", { name: "Rivian" })).toBeTruthy();
    // No action column when no row has an action.
    expect(rows[0].querySelectorAll("td").length).toBe(2);
  });
});
