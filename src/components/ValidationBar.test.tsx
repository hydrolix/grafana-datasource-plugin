import React from "react";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import "@testing-library/jest-dom";
import { createTheme } from "@grafana/data";
import { toValidationState, ValidationBar } from "./ValidationBar";
import { CostTier, EstimateResult } from "../types";

describe("ValidationBar", () => {
  it("renders an empty bar when idle", () => {
    render(<ValidationBar state={{ status: "idle" }} />);
    expect(screen.getByTestId("query-validation-bar")).toBeEmptyDOMElement();
  });

  it("shows a spinner while validating", () => {
    render(<ValidationBar state={{ status: "validating" }} />);
    expect(screen.getByText(/Validating query/i)).toBeInTheDocument();
  });

  it("shows the success state", () => {
    render(<ValidationBar state={{ status: "valid" }} />);
    expect(screen.getByText("Query is valid")).toBeInTheDocument();
  });

  it("shows the error message", () => {
    render(
      <ValidationBar state={{ status: "error", message: "Missing columns" }} />
    );
    expect(screen.getByText("Missing columns")).toBeInTheDocument();
    expect(screen.queryByText("Query is valid")).not.toBeInTheDocument();
  });

  it("shows the warning message", () => {
    render(
      <ValidationBar
        state={{ status: "warning", message: "Primary key not filtered" }}
      />
    );
    expect(screen.getByText("Primary key not filtered")).toBeInTheDocument();
  });
});

describe("ValidationBar scan estimate", () => {
  const theme = createTheme();
  const result: EstimateResult = {
    rows: 2_100_000_000,
    partitions: 340,
    bytes: 0,
  };
  const estimate = () => screen.queryByTestId("query-scan-estimate");

  it("renders nothing without an estimate or when idle", () => {
    const { rerender } = render(<ValidationBar state={{ status: "valid" }} />);
    expect(estimate()).not.toBeInTheDocument();
    rerender(
      <ValidationBar
        state={{ status: "valid" }}
        estimate={{ status: "idle" }}
      />
    );
    expect(estimate()).not.toBeInTheDocument();
  });

  it("keeps the validation result on the left", () => {
    render(
      <ValidationBar
        state={{ status: "valid" }}
        estimate={{ status: "estimating" }}
      />
    );
    expect(screen.getByText("Query is valid")).toBeInTheDocument();
  });

  it("shows a muted estimating state", () => {
    render(
      <ValidationBar
        state={{ status: "valid" }}
        estimate={{ status: "estimating" }}
      />
    );
    expect(estimate()).toHaveTextContent("Estimating…");
    expect(estimate()).toHaveStyle({ color: theme.colors.text.secondary });
  });

  it.each<[CostTier, string]>([
    ["cheap", theme.colors.success.text],
    ["risky", theme.colors.warning.text],
    ["expensive", theme.colors.error.text],
  ])("colors a %s estimate", (tier, color) => {
    render(
      <ValidationBar
        state={{ status: "valid" }}
        estimate={{ status: "ready", result: { ...result, tier } }}
      />
    );
    expect(estimate()).toHaveTextContent(
      "~2.1B rows scanned · 340 partitions · 0 B"
    );
    expect(screen.getByText(/rows scanned/)).toHaveStyle({ color });
  });

  it("appends the max-partitions excess in the error color", () => {
    render(
      <ValidationBar
        state={{ status: "valid" }}
        estimate={{
          status: "ready",
          result: { ...result, tier: "cheap", maxPartitions: 300 },
        }}
      />
    );
    const exceeds = screen.getByText(
      "· exceeds hdx_query_max_partitions = 300"
    );
    expect(exceeds).toHaveStyle({ color: theme.colors.error.text });
    expect(screen.getByText(/rows scanned/)).toHaveStyle({
      color: theme.colors.success.text,
    });
  });

  it("explains a ready estimate in its tooltip", async () => {
    render(
      <ValidationBar
        state={{ status: "valid" }}
        estimate={{ status: "ready", result: { ...result, tier: "cheap" } }}
      />
    );
    await userEvent.hover(screen.getByText(/rows scanned/));
    expect(
      await screen.findByText(
        "Upper bound from partition metadata; the query may read less. Experimental."
      )
    ).toBeInTheDocument();
  });

  it("shows a muted unavailable state with the reason in its tooltip", async () => {
    render(
      <ValidationBar
        state={{ status: "valid" }}
        estimate={{ status: "unavailable", reason: "catalog access denied" }}
      />
    );
    const unavailable = screen.getByText("Estimate unavailable");
    expect(unavailable).toHaveStyle({ color: theme.colors.text.secondary });
    await userEvent.hover(unavailable);
    expect(
      await screen.findByText("catalog access denied")
    ).toBeInTheDocument();
  });
});

describe("toValidationState", () => {
  it.each([
    [{}, { status: "valid" }],
    [{ skipped: true }, { status: "idle" }],
    [{ error: "bad" }, { status: "error", message: "bad" }],
    [{ warning: "careful" }, { status: "warning", message: "careful" }],
    [
      { warning: "careful", unfilteredPrimaryKey: true },
      { status: "warning", message: "careful", unfilteredPrimaryKey: true },
    ],
    [
      { error: "bad", warning: "careful" },
      { status: "error", message: "bad" },
    ],
  ])("maps %j to %j", (result, expected) => {
    expect(toValidationState(result)).toEqual(expected);
  });
});
