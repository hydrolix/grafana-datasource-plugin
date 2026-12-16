import { dateTime, TimeRange } from "@grafana/data";
import {
  estimateKey,
  estimateText,
  formatBytes,
  formatCount,
  toEstimateState,
} from "./scanEstimate";

function rangeAt(from: string, to: string): TimeRange {
  return {
    from: dateTime(from),
    to: dateTime(to),
    raw: { from, to },
  };
}

describe("formatCount", () => {
  it.each([
    [950, "950"],
    [1000, "1K"],
    [1_250_000, "1.3M"],
    [2_100_000_000, "2.1B"],
    [3e12, "3T"],
    [999_950, "1M"],
  ])("formats %d as %s", (count, expected) => {
    expect(formatCount(count)).toBe(expected);
  });
});

describe("formatBytes", () => {
  it.each([
    [0, "0 B"],
    [1536, "1.5 KiB"],
    [1.2 * 2 ** 40, "1.2 TiB"],
    [1023.95 * 1024, "1 MiB"],
  ])("formats %d as %s", (bytes, expected) => {
    expect(formatBytes(bytes)).toBe(expected);
  });
});

describe("estimateText", () => {
  const result = {
    rows: 2_100_000_000,
    partitions: 1340,
    bytes: 1.2 * 2 ** 40,
  };

  it("summarises rows, partitions and bytes", () => {
    expect(estimateText(result)).toBe(
      "~2.1B rows scanned · 1,340 partitions · 1.2 TiB"
    );
  });

  it("prefixes a whole-table scan", () => {
    expect(estimateText({ ...result, wholeTable: true })).toMatch(
      /^whole table: ~/
    );
  });
});

describe("toEstimateState", () => {
  const result = { rows: 1, partitions: 1, bytes: 1 };

  it("maps skipped to idle", () => {
    expect(toEstimateState({ ...result, skipped: true })).toEqual({
      status: "idle",
    });
  });

  it("maps unavailable to its reason", () => {
    expect(toEstimateState({ ...result, unavailable: "no stats" })).toEqual({
      status: "unavailable",
      reason: "no stats",
    });
  });

  it("maps a result to ready", () => {
    expect(toEstimateState(result)).toEqual({ status: "ready", result });
  });
});

describe("estimateKey", () => {
  it("is stable within a minute and changes across it", () => {
    const base = estimateKey(
      "v",
      rangeAt("2026-01-01T10:00:05Z", "2026-01-01T11:00:05Z")
    );
    expect(
      estimateKey("v", rangeAt("2026-01-01T10:00:55Z", "2026-01-01T11:00:55Z"))
    ).toBe(base);
    expect(
      estimateKey("v", rangeAt("2026-01-01T10:01:00Z", "2026-01-01T11:00:05Z"))
    ).not.toBe(base);
  });
});
