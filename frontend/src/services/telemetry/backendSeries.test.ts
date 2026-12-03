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

const pt = (timestamp: number, value = 1, count = 1): AggregatedPoint => ({
  timestamp,
  value,
  min: value,
  max: value,
  count,
});

const result = (...timestamps: number[]): RemoteHistoryResult => ({
  source: "1m",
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

describe("mergeRemoteWithLive", () => {
  it("uses remote points strictly before the first live point, then live", () => {
    const merged = mergeRemoteWithLive([pt(10), pt(20), pt(30), pt(40)], [pt(30, 9), pt(40, 9)]);
    expect(merged.map((p) => p.timestamp)).toEqual([10, 20, 30, 40]);
    expect(merged[2]!.value).toBe(9);
    expect(merged[1]!.value).toBe(1);
  });

  it("returns remote when there are no live points", () => {
    expect(mergeRemoteWithLive([pt(1), pt(2)], [])).toEqual([pt(1), pt(2)]);
  });

  it("returns live when remote is empty", () => {
    expect(mergeRemoteWithLive([], [pt(5)])).toEqual([pt(5)]);
  });
});

describe("composeBackendSeries", () => {
  const retry = (): void => undefined;

  it("maps idle to an empty ready series", () => {
    const s = composeBackendSeries({ status: "idle" }, [], retry);
    expect(s.status).toBe("ready");
    expect(s.points).toEqual([]);
  });

  it("maps loading and error", () => {
    expect(composeBackendSeries({ status: "loading" }, [pt(1)], retry).status).toBe("loading");
    const err = composeBackendSeries({ status: "error", message: "bad" }, [], retry);
    expect(err.status).toBe("error");
    if (err.status === "error") {
      expect(err.error).toBe("bad");
      expect(err.retry).toBe(retry);
    }
  });

  it("composes remote head with live tail and exposes source and refresh error", () => {
    const view = {
      status: "ready" as const,
      result: { source: "1h" as const, points: [pt(10, 2, 4), pt(20, 4, 4)] },
      refreshError: "stale",
    };
    const s = composeBackendSeries(view, [pt(20, 8, 2)], retry);
    expect(s.status).toBe("ready");
    expect(s.points.map((p) => p.timestamp)).toEqual([10, 20]);
    expect(s.synthesised).toBe(false);
    expect(s.stats.count).toBe(6);
    expect(s.stats.mean).toBeCloseTo((2 * 4 + 8 * 2) / 6, 10);
    if (s.status === "ready") {
      expect(s.source).toBe("1h");
      expect(s.refreshError).toBe("stale");
    }
  });
});
