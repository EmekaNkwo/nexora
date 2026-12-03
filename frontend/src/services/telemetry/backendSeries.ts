import { METRIC_AGGREGATION, type AggregationMode } from "@/services/telemetry/aggregation";
import type { HistorySource, RemoteHistoryResult } from "@/services/telemetry/remoteHistory";
import type { AggregatedPoint, MetricKey, MetricStats } from "@/types/telemetry";
import { EMPTY_METRIC_STATS, summariseAggregated } from "@/utils/calculations/stats";

/**
 * Pure logic behind backend-mode chart series. The React hooks are thin
 * wrappers over this module so request races, stale-while-revalidate and the
 * remote/live seam can be unit tested without a DOM.
 */

interface SeriesBase {
  readonly points: readonly AggregatedPoint[];
  readonly stats: MetricStats;
  /** True when part of the window was regenerated rather than recorded. */
  readonly synthesised: boolean;
  /** Timestamp from which points are real recorded samples. */
  readonly liveFrom: number | undefined;
}

export type TelemetrySeries =
  | (SeriesBase & {
      readonly status: "ready";
      /** Backend mode: resolution of the server-side portion. */
      readonly source?: HistorySource;
      /** Backend mode: a background refresh failed; this data is the last good copy. */
      readonly refreshError?: string;
    })
  | (SeriesBase & { readonly status: "loading" })
  | (SeriesBase & {
      readonly status: "error";
      readonly error: string;
      readonly retry: () => void;
    });

export const EMPTY_SERIES: TelemetrySeries = {
  points: [],
  stats: EMPTY_METRIC_STATS,
  synthesised: false,
  liveFrom: undefined,
  status: "ready",
};

/** The latest settled outcome of a request, tagged with the identity it answered. */
export interface RemoteSnapshot {
  readonly identity: string;
  readonly result?: RemoteHistoryResult;
  readonly error?: string;
}

export type RemoteView =
  | { readonly status: "idle" }
  | { readonly status: "loading" }
  | {
      readonly status: "ready";
      readonly result: RemoteHistoryResult;
      readonly refreshError?: string;
    }
  | { readonly status: "error"; readonly message: string };

export function applySuccess(
  _previous: RemoteSnapshot | undefined,
  identity: string,
  result: RemoteHistoryResult,
): RemoteSnapshot {
  return { identity, result };
}

/** A failed refresh of the same identity keeps its last good result. */
export function applyFailure(
  previous: RemoteSnapshot | undefined,
  identity: string,
  message: string,
): RemoteSnapshot {
  if (previous?.identity === identity && previous.result) {
    return { identity, result: previous.result, error: message };
  }
  return { identity, error: message };
}

/**
 * What the UI should show. A snapshot answering a different identity (a late
 * response after the device, metric or range changed) is ignored.
 */
export function deriveRemoteView(
  active: boolean,
  identity: string,
  snapshot: RemoteSnapshot | undefined,
): RemoteView {
  if (!active) return { status: "idle" };
  if (!snapshot || snapshot.identity !== identity) return { status: "loading" };
  if (snapshot.result) {
    return { status: "ready", result: snapshot.result, refreshError: snapshot.error };
  }
  return { status: "error", message: snapshot.error ?? "Could not load history" };
}

/**
 * Server rollups are averages. Where the local aggregation mode for a metric is
 * derivable from an average, convert so the line does not jump at the seam:
 * `sum` metrics become avg * count. `last` metrics (battery) cannot be derived
 * from an average and keep the bucket average, which for a slowly draining
 * value is within one bucket of the last reading.
 */
function toLocalMode(point: AggregatedPoint, mode: AggregationMode): number {
  return mode === "sum" ? point.value * point.count : point.value;
}

/**
 * Server points for everything older than the live buffer, then the locally
 * aggregated live data.
 *
 * Server timestamps are bucket starts; local ones are bucket centres, so remote
 * points are shifted by half a bucket. The cut is at a bucket boundary: a
 * remote bucket whose interval [ts, ts + bucketMs) reaches the first raw live
 * sample is dropped, so every instant is counted by exactly one side. That
 * trades up to one bucket of history for never double counting samples.
 */
export function mergeRemoteWithLive(
  remote: RemoteHistoryResult,
  live: readonly AggregatedPoint[],
  firstLiveTs: number | undefined,
  metric: MetricKey,
): readonly AggregatedPoint[] {
  const mode = METRIC_AGGREGATION[metric];
  const { bucketMs } = remote;
  const head: AggregatedPoint[] = [];
  for (const point of remote.points) {
    if (firstLiveTs !== undefined && live.length > 0 && point.timestamp + bucketMs > firstLiveTs) {
      continue;
    }
    head.push({
      ...point,
      timestamp: point.timestamp + bucketMs / 2,
      value: toLocalMode(point, mode),
    });
  }
  return [...head, ...live];
}

export interface ComposeContext {
  readonly metric: MetricKey;
  /** Raw timestamp of the first live-buffer sample inside the window. */
  readonly firstLiveTs: number | undefined;
  /** Latest raw reading from the live buffer. */
  readonly latest: number | undefined;
}

export function composeBackendSeries(
  view: RemoteView,
  live: readonly AggregatedPoint[],
  retry: () => void,
  context: ComposeContext,
): TelemetrySeries {
  switch (view.status) {
    case "idle":
      return EMPTY_SERIES;
    case "loading":
      return { ...EMPTY_SERIES, status: "loading" };
    case "error":
      return { ...EMPTY_SERIES, status: "error", error: view.message, retry };
    case "ready": {
      const points = mergeRemoteWithLive(view.result, live, context.firstLiveTs, context.metric);
      const summary = summariseAggregated(points, METRIC_AGGREGATION[context.metric]);
      return {
        points,
        stats: context.latest === undefined ? summary : { ...summary, last: context.latest },
        synthesised: false,
        liveFrom: undefined,
        status: "ready",
        source: view.result.source,
        refreshError: view.refreshError,
      };
    }
  }
}
