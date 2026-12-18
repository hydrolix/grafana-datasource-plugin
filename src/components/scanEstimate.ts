import { DateTime, TimeRange } from "@grafana/data";
import { EstimateResult, EstimateState } from "../types";

const MS_PER_MINUTE = 60000;

/** Re-estimates only when the validated query or the minute-snapped range changes. */
export function estimateKey(validationKey: string, range?: TimeRange): string {
  const from = range ? snapToMinute(range.from) : 0;
  const to = range ? snapToMinute(range.to) : 0;
  return `${validationKey}|${from}|${to}`;
}

function snapToMinute(time: DateTime): number {
  return Math.floor(time.valueOf() / MS_PER_MINUTE);
}

function scaled(value: number, base: number, units: string[]): string {
  let unitIndex = 0;
  let scaledValue = value;
  while (scaledValue >= base && unitIndex < units.length - 1) {
    scaledValue /= base;
    unitIndex++;
  }
  // One decimal, dropping a trailing ".0".
  let rounded = Number(scaledValue.toFixed(1));
  // Rounding can reach the base (999.95K -> 1000K): carry into the next unit.
  if (rounded >= base && unitIndex < units.length - 1) {
    rounded = Number((rounded / base).toFixed(1));
    unitIndex++;
  }
  return `${rounded}${units[unitIndex]}`;
}

export function formatCount(count: number): string {
  return scaled(count, 1000, ["", "K", "M", "B", "T"]);
}

export function formatBytes(bytes: number): string {
  return scaled(bytes, 1024, [" B", " KiB", " MiB", " GiB", " TiB", " PiB"]);
}

export function estimateText(result: EstimateResult): string {
  const partitions = result.partitions.toLocaleString("en-US");
  const text = `~${formatCount(result.rows)} rows scanned · ${partitions} partitions · ${formatBytes(result.bytes)}`;
  return result.wholeTable ? `whole table: ${text}` : text;
}

export function toEstimateState(result: EstimateResult): EstimateState {
  if (result.skipped) {
    return { status: "idle" };
  }
  if (result.unavailable) {
    return { status: "unavailable", reason: result.unavailable };
  }
  return { status: "ready", result };
}
