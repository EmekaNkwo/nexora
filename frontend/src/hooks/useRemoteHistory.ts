"use client";

import { useCallback, useEffect, useState } from "react";

import { fetchHistory, type RemoteHistoryResult } from "@/services/telemetry/remoteHistory";
import type { MetricKey, MetricStats, TimeRange } from "@/types/telemetry";
import { EMPTY_METRIC_STATS, summarise } from "@/utils/calculations/stats";

export type RemoteHistoryState =
  | { readonly status: "idle" }
  | { readonly status: "loading" }
  | { readonly status: "ready"; readonly result: RemoteHistoryResult }
  | { readonly status: "error"; readonly message: string };

export interface RemoteHistory {
  readonly state: RemoteHistoryState;
  readonly retry: () => void;
}

interface Settled {
  readonly key: string;
  readonly outcome:
    | { readonly status: "ready"; readonly result: RemoteHistoryResult }
    | { readonly status: "error"; readonly message: string };
}

const IDLE: RemoteHistoryState = { status: "idle" };
const LOADING: RemoteHistoryState = { status: "loading" };
const FALLBACK_MESSAGE = "Could not load history";

function isAbortError(error: unknown): boolean {
  return error instanceof DOMException && error.name === "AbortError";
}

/**
 * Loads history from the backend for one device, metric and range.
 *
 * A change of device, metric or range (or unmount) aborts the in-flight
 * request; aborts never surface as errors. Loading is derived — a settled
 * result only counts if it belongs to the current request key — so no state is
 * set synchronously inside the effect.
 *
 * `now` is the quantised clock; 0 means "not mounted yet" and issues nothing.
 */
export function useRemoteHistory(
  enabled: boolean,
  deviceId: string | null | undefined,
  metric: MetricKey,
  range: TimeRange,
  now: number,
): RemoteHistory {
  const [settled, setSettled] = useState<Settled | undefined>(undefined);
  const [attempt, setAttempt] = useState(0);

  const active = enabled && !!deviceId && now > 0;
  const key = `${deviceId ?? ""}|${metric}|${range.key}|${now}|${attempt}`;

  useEffect(() => {
    if (!active || !deviceId) return;
    const controller = new AbortController();

    fetchHistory(deviceId, metric, range, now, fetch, undefined, controller.signal).then(
      (result) => {
        if (controller.signal.aborted) return;
        setSettled({ key, outcome: { status: "ready", result } });
      },
      (error: unknown) => {
        if (controller.signal.aborted || isAbortError(error)) return;
        const message = error instanceof Error ? error.message : FALLBACK_MESSAGE;
        setSettled({ key, outcome: { status: "error", message } });
      },
    );

    return () => controller.abort();
  }, [active, deviceId, metric, range, now, key]);

  const retry = useCallback(() => setAttempt((count) => count + 1), []);

  const state: RemoteHistoryState = !active
    ? IDLE
    : settled?.key === key
      ? settled.outcome
      : LOADING;

  return { state, retry };
}

/** Summary statistics for server-aggregated points. */
export function statsFromRemote(result: RemoteHistoryResult): MetricStats {
  if (result.points.length === 0) return EMPTY_METRIC_STATS;
  const base = summarise(result.points.map((point) => point.value));
  return {
    ...base,
    min: Math.min(...result.points.map((point) => point.min)),
    max: Math.max(...result.points.map((point) => point.max)),
    count: result.points.reduce((sum, point) => sum + point.count, 0),
  };
}
