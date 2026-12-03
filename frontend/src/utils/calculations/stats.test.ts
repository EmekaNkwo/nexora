import { describe, expect, it } from "vitest";

import { EMPTY_METRIC_STATS, summariseAggregated } from "@/utils/calculations/stats";

const point = (timestamp: number, value: number, min: number, max: number, count: number) => ({
  timestamp,
  value,
  min,
  max,
  count,
});

describe("summariseAggregated", () => {
  it("returns empty stats for no points", () => {
    expect(summariseAggregated([])).toBe(EMPTY_METRIC_STATS);
  });

  it("weights the mean by sample count", () => {
    const stats = summariseAggregated([point(1, 10, 9, 11, 1), point(2, 20, 18, 22, 9)]);
    expect(stats.mean).toBeCloseTo(19, 10);
    expect(stats.count).toBe(10);
  });

  it("takes min/max from the bucket envelopes", () => {
    const stats = summariseAggregated([point(1, 10, 2, 11, 3), point(2, 20, 18, 40, 3)]);
    expect(stats.min).toBe(2);
    expect(stats.max).toBe(40);
  });

  it("reports last value and delta from first to last bucket", () => {
    const stats = summariseAggregated([point(1, 10, 9, 11, 2), point(2, 14, 13, 15, 2)]);
    expect(stats.last).toBe(14);
    expect(stats.delta).toBe(4);
  });

  it("leaves stdDev at 0 because bucket data cannot yield a sample deviation", () => {
    const stats = summariseAggregated([point(1, 10, 1, 19, 5), point(2, 20, 11, 29, 5)]);
    expect(stats.stdDev).toBe(0);
  });

  it("for sum-mode metrics divides the summed values by the sample count", () => {
    // Two buckets holding 6 and 4 events from 3 and 2 samples: mean 2 per sample.
    const stats = summariseAggregated(
      [point(1, 6, 0, 4, 3), point(2, 4, 0, 3, 2)],
      "sum",
    );
    expect(stats.mean).toBeCloseTo(2, 10);
  });
});
