import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { EmptyState, ErrorNote, Spinner } from "../src/components/ui";

describe("shared async states", () => {
  it("announces loading and errors and gives empty data actionable context", () => {
    render(
      <>
        <Spinner label="Loading providers" />
        <ErrorNote message="The gateway did not respond." />
        <EmptyState title="No providers yet" hint="Send a request to populate health data." />
      </>
    );

    expect(screen.getByRole("status").textContent).toContain("Loading providers");
    expect(screen.getByRole("alert").textContent).toContain("The gateway did not respond.");
    expect(screen.getByText("No providers yet")).toBeTruthy();
    expect(screen.getByText("Send a request to populate health data.")).toBeTruthy();
  });
});
