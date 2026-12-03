"use client";

import { useCallback, useEffect, useMemo, useState } from "react";

import {
  applyFailure,
  applySuccess,
  deriveRemoteView,
  type RemoteSnapshot,
  type RemoteView,
} from "@/services/telemetry/backendSeries";
import { fetchHistory, isAbortError } from "@/services/telemetry/remoteHistory";
import type { MetricKey, TimeRange } from "@/types/telemetry";

export interface RemoteHistory {
  readonly view: RemoteView;
  readonly retry: () => void;
}

const FALLBACK_MESSAGE = "Could not load history";

/**
 * Thin React wrapper over the pure state helpers in `backendSeries`.
 *
 * Request identity is device|metric|range|attempt. The quantised clock `now`
 * only triggers a refetch: the previous result stays on screen while it runs
 * (stale-while-revalidate). A change of identity or unmount aborts the
 * in-flight request, and aborts never become errors. `now === 0` means "not
 * mounted yet" and is idle, not loading.
 */
export function useRemoteHistory(
  enabled: boolean,
  deviceId: string | null | undefined,
  metric: MetricKey,
  range: TimeRange,
  now: number,
): RemoteHistory {
  const [snapshot, setSnapshot] = useState<RemoteSnapshot | undefined>(undefined);
  const [attempt, setAttempt] = useState(0);

  const active = enabled && !!deviceId && now > 0;
  const identity = `${deviceId ?? ""}|${metric}|${range.key}|${attempt}`;

  useEffect(() => {
    if (!active || !deviceId) return;
    const controller = new AbortController();

    fetchHistory(deviceId, metric, range, now, fetch, undefined, controller.signal).then(
      (result) => {
        if (controller.signal.aborted) return;
        setSnapshot((previous) => applySuccess(previous, identity, result));
      },
      (error: unknown) => {
        if (controller.signal.aborted || isAbortError(error)) return;
        const message = error instanceof Error ? error.message : FALLBACK_MESSAGE;
        setSnapshot((previous) => applyFailure(previous, identity, message));
      },
    );

    return () => controller.abort();
  }, [active, deviceId, metric, range, now, identity]);

  const retry = useCallback(() => setAttempt((count) => count + 1), []);
  const view = useMemo(
    () => deriveRemoteView(active, identity, snapshot),
    [active, identity, snapshot],
  );

  return useMemo(() => ({ view, retry }), [view, retry]);
}
