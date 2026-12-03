import { describe, expect, it } from "vitest";

import {
  applyFailure,
  applySuccess,
  composeBackendSeries,
  deriveRemoteView,
  mergeRemoteWithLive,
  type RemoteSnapshot,
} from "@/services/telemetry/backendSeries";
import type { RemoteHistoryResult } from "@/services/telemetry/remoteHistory";
import type { AggregatedPoint } from "@/types/telemetry";
import { summariseAggregated } from "@/utils/calculations/stats";

const pt = (timestamp: number, value = 1, count = 1): AggregatedPoint => ({
  timestamp,
  value,
  min: value,
  max: value,
  count,
});

const result = (...timestamps: number[]): RemoteHistoryResult => ({
  source: "1m",
  bucketMs: 10,
  points: timestamps.map((t) => pt(t, 5)),
});

describe("deriveRemoteView", () => {
  it("is idle when inactive, never loading", () => {
    expect(deriveRemoteView(false, "a", undefined)).toEqual({ status: "idle" });
    expect(deriveRemoteView(false, "a", applySuccess(undefined, "a", result(1)))).toEqual({
      status: "idle",
    });
  });

  it("is loading when no snapshot exists for the current identity", () => {
    expect(deriveRemoteView(true, "a", undefined)).toEqual({ status: "loading" });
  });

  it("ignores a late result that belongs to a previous identity (race guard)", () => {
    const stale = applySuccess(undefined, "device-1|temperature|1H|0", result(1));
    expect(deriveRemoteView(true, "device-2|temperature|1H|0", stale)).toEqual({
      status: "loading",
    });
  });

  it("is ready with the result for the current identity", () => {
    const view = deriveRemoteView(true, "a", applySuccess(undefined, "a", result(1)));
    expect(view).toEqual({ status: "ready", result: result(1), refreshError: undefined });
  });

  it("is error when the first load for an identity fails", () => {
    const view = deriveRemoteView(true, "a", applyFailure(undefined, "a", "boom"));
    expect(view).toEqual({ status: "error", message: "boom" });
  });
});

describe("stale-while-revalidate", () => {
  it("keeps the previous result when a refresh of the same identity fails", () => {
    const first = applySuccess(undefined, "a", result(1, 2));
    const failed = applyFailure(first, "a", "network down");
    const view = deriveRemoteView(true, "a", failed);
    expect(view).toEqual({ status: "ready", result: result(1, 2), refreshError: "network down" });
  });

  it("clears the refresh error after a later success", () => {
    const first = applySuccess(undefined, "a", result(1));
    const failed = applyFailure(first, "a", "x");
    const next = applySuccess(failed, "a", result(1, 2));
    expect(deriveRemoteView(true, "a", next)).toEqual({
      status: "ready",
      result: result(1, 2),
      refreshError: undefined,
    });
  });

  it("does not carry a result across identities when a failure arrives", () => {
    const first = applySuccess(undefined, "a", result(1));
    const failed = applyFailure(first, "b", "nope");
    expect(deriveRemoteView(true, "b", failed)).toEqual({ status: "error", message: "nope" });
  });

  it("does not mutate the previous snapshot", () => {
    const first: RemoteSnapshot = applySuccess(undefined, "a", result(1));
    const copy = JSON.stringify(first);
    applyFailure(first, "a", "x");
    expect(JSON.stringify(first)).toBe(copy);
  });
});

const MIN = 60_000;
const HOUR = 60 * MIN;

/** Server-style buckets: START timestamps on a grid, avg value, given count. */
function serverBuckets(start: number, bucketMs: number, n: number, count: number, value = 10) {
  return Array.from({ length: n }, (_, i) => ({
    timestamp: start + i * bucketMs,
    value,
    min: value - 1,
    max: value + 1,
    count,
  }));
}

/** Local-style live buckets: CENTRE timestamps, one sample per bucket. */
function liveBuckets(firstSample: number, bucketMs: number, n: number, value = 20) {
  return Array.from({ length: n }, (_, i) => ({
    timestamp: firstSample + i * bucketMs + bucketMs / 2,
    value,
    min: value,
    max: value,
    count: 1,
  }));
}

function intervals(points: readonly AggregatedPoint[], bucketMs: number) {
  return points.map((p) => [p.timestamp - bucketMs / 2, p.timestamp + bucketMs / 2] as const);
}

describe("mergeRemoteWithLive", () => {
  it("normalises server start stamps to centres", () => {
    const merged = mergeRemoteWithLive(
      { source: "1m", bucketMs: 1000, points: [pt(0), pt(1000)] },
      [],
      undefined,
      "temperature",
    );
    expect(merged.map((p) => p.timestamp)).toEqual([500, 1500]);
  });

  it("returns only normalised remote when the live buffer is empty", () => {
    const remote = serverBuckets(0, 30_000, 120, 15);
    const merged = mergeRemoteWithLive(
      { source: "raw", bucketMs: 30_000, points: remote },
      [],
      undefined,
      "temperature",
    );
    expect(merged).toHaveLength(120);
  });

  it("1H: cuts at the bucket boundary so each instant has one source (30s grid)", () => {
    const bucketMs = 30_000;
    const start = 1_800_000_000_000 - (1_800_000_000_000 % bucketMs);
    const remote = serverBuckets(start, bucketMs, 120, 15);
    // Live buffer begins mid-way through remote bucket #100.
    const firstLive = start + 100 * bucketMs + 12_000;
    const live = liveBuckets(start + 100 * bucketMs, bucketMs, 20).map((p, i) =>
      i === 0 ? { ...p } : p,
    );
    const merged = mergeRemoteWithLive(
      { source: "raw", bucketMs, points: remote },
      live,
      firstLive,
      "temperature",
    );

    const remoteKept = merged.filter((p) => p.value === 10);
    expect(remoteKept).toHaveLength(100); // buckets 0..99; #100 reaches firstLive
    // No overlap between consecutive intervals and no gap beyond one bucket.
    const iv = intervals(merged, bucketMs);
    for (let i = 1; i < iv.length; i += 1) {
      expect(iv[i]![0]).toBeGreaterThanOrEqual(iv[i - 1]![1]);
      expect(iv[i]![0] - iv[i - 1]![1]).toBeLessThanOrEqual(bucketMs);
    }
    // Counts: remote before the cut + live samples, nothing double counted.
    expect(summariseAggregated(merged).count).toBe(100 * 15 + 20);
  });

  it("30D: 4h server buckets against a small live buffer", () => {
    const bucketMs = 4 * HOUR;
    const start = 0;
    const remote = serverBuckets(start, bucketMs, 180, 240);
    const firstLive = start + 179 * bucketMs + HOUR; // live buffer sits inside last bucket
    const live = liveBuckets(firstLive, 4 * MIN, 30);
    const merged = mergeRemoteWithLive(
      { source: "1h", bucketMs, points: remote },
      live,
      firstLive,
      "temperature",
    );
    expect(merged.filter((p) => p.value === 10)).toHaveLength(179);
    expect(summariseAggregated(merged).count).toBe(179 * 240 + 30);
  });

  it("drops all remote buckets when the live buffer covers the whole window", () => {
    const bucketMs = 30_000;
    const remote = serverBuckets(1_000_000, bucketMs, 10, 15);
    const merged = mergeRemoteWithLive(
      { source: "raw", bucketMs, points: remote },
      liveBuckets(1_000_000, bucketMs, 10),
      1_000_000,
      "temperature",
    );
    expect(merged.every((p) => p.value === 20)).toBe(true);
    expect(merged).toHaveLength(10);
  });

  it("converts server averages into the local sum mode for motion", () => {
    const merged = mergeRemoteWithLive(
      { source: "1m", bucketMs: 1000, points: [{ timestamp: 0, value: 0.5, min: 0, max: 1, count: 8 }] },
      [],
      undefined,
      "motion",
    );
    expect(merged[0]!.value).toBe(4);
  });

  it("keeps the server average for last-mode metrics (battery)", () => {
    const merged = mergeRemoteWithLive(
      { source: "1m", bucketMs: 1000, points: [{ timestamp: 0, value: 80, min: 79, max: 81, count: 8 }] },
      [],
      undefined,
      "battery",
    );
    expect(merged[0]!.value).toBe(80);
  });
});

describe("composeBackendSeries", () => {
  const retry = (): void => undefined;
  const ctx = { metric: "temperature" as const, firstLiveTs: undefined, latest: undefined };

  it("maps idle to an empty ready series", () => {
    const s = composeBackendSeries({ status: "idle" }, [], retry, ctx);
    expect(s.status).toBe("ready");
    expect(s.points).toEqual([]);
  });

  it("maps loading and error", () => {
    expect(composeBackendSeries({ status: "loading" }, [pt(1)], retry, ctx).status).toBe(
      "loading",
    );
    const err = composeBackendSeries({ status: "error", message: "bad" }, [], retry, ctx);
    expect(err.status).toBe("error");
    if (err.status === "error") {
      expect(err.error).toBe("bad");
      expect(err.retry).toBe(retry);
    }
  });

  it("composes, reports source and refresh error, and uses the latest raw reading", () => {
    const view = {
      status: "ready" as const,
      result: { source: "1h" as const, bucketMs: 10, points: [pt(0, 2, 4), pt(10, 4, 4)] },
      refreshError: "stale",
    };
    const live = [{ timestamp: 105, value: 8, min: 8, max: 8, count: 2 }];
    const s = composeBackendSeries(view, live, retry, {
      metric: "temperature",
      firstLiveTs: 100,
      latest: 7.5,
    });
    expect(s.status).toBe("ready");
    expect(s.synthesised).toBe(false);
    expect(s.stats.count).toBe(10);
    expect(s.stats.last).toBe(7.5);
    if (s.status === "ready") {
      expect(s.source).toBe("1h");
      expect(s.refreshError).toBe("stale");
    }
  });
});
