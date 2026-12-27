import type { AdminUsageRow } from "@jiacheng2004/polaris";
import type { Point } from "./charts";

/** Turns usage rows, one per day, into the points of a line. */
export function requestsPerDay(rows: AdminUsageRow[]): Point[] {
  return rows.map((row) => ({ x: Date.parse(row.key), y: row.requests }));
}

/** Returns the most expensive rows. */
export function topByCost(rows: AdminUsageRow[], count: number): { label: string; value: number }[] {
  return [...rows]
    .sort((a, b) => b.cost_usd - a.cost_usd)
    .slice(0, count)
    .map((row) => ({ label: row.key, value: row.cost_usd }));
}
