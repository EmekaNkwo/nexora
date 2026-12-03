import { stitchSeries } from "@/services/telemetry/history";
import type { HistorySource, RemoteHistoryResult } from "@/services/telemetry/remoteHistory";
import type { AggregatedPoint, MetricStats } from "@/types/telemetry";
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
 * Server points for everything older than the live buffer, then the locally
 * aggregated live data — the same seam the simulator uses with regenerated
 * history, with real server data substituted.
 */
export function mergeRemoteWithLive(
  remote: readonly AggregatedPoint[],
  live: readonly AggregatedPoint[],
): readonly AggregatedPoint[] {
  return stitchSeries(remote, live);
}

export function composeBackendSeries(
  view: RemoteView,
  live: readonly AggregatedPoint[],
  retry: () => void,
): TelemetrySeries {
  switch (view.status) {
    case "idle":
      return EMPTY_SERIES;
    case "loading":
      return { ...EMPTY_SERIES, status: "loading" };
    case "error":
      return { ...EMPTY_SERIES, status: "error", error: view.message, retry };
    case "ready": {
      const points = mergeRemoteWithLive(view.result.points, live);
      return {
        points,
        stats: summariseAggregated(points),
        synthesised: false,
        liveFrom: undefined,
        status: "ready",
        source: view.result.source,
        refreshError: view.refreshError,
      };
    }
  }
}
