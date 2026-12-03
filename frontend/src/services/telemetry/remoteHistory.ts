import { isFiniteNumber, isRecord } from "@/services/websocket/eventGuards";
import { backendUrl } from "@/services/websocket/transport";
import type { AggregatedPoint, MetricKey, TimeRange } from "@/types/telemetry";

/**
 * History from the Go backend.
 *
 * In backend mode the server owns long-range history (raw / 1m / 1h rollups),
 * so nothing is regenerated locally. Every byte of the response is untrusted,
 * so it is validated with type guards before it reaches a chart.
 */

export type HistorySource = "raw" | "1m" | "1h";

export interface RemoteHistoryResult {
  readonly source: HistorySource;
  /** Width the server bucketed with; point timestamps are bucket START times. */
  readonly bucketMs: number;
  readonly points: readonly AggregatedPoint[];
}

const INVALID_RESPONSE = "Invalid history response";
const UNREACHABLE = "Could not reach the Nexora backend. Check your connection and try again.";
const NO_BACKEND = "No Nexora backend is configured (NEXT_PUBLIC_NEXORA_BACKEND is unset).";

const SOURCES: readonly string[] = ["raw", "1m", "1h"];

interface ErrorBody {
  readonly message: string;
}

function isHistorySource(value: unknown): value is HistorySource {
  return typeof value === "string" && SOURCES.includes(value);
}

function isAggregatedPoint(value: unknown): value is AggregatedPoint {
  return (
    isRecord(value) &&
    isFiniteNumber(value.timestamp) &&
    isFiniteNumber(value.value) &&
    isFiniteNumber(value.min) &&
    isFiniteNumber(value.max) &&
    isFiniteNumber(value.count)
  );
}

function isErrorBody(value: unknown): value is ErrorBody {
  return isRecord(value) && typeof value.message === "string" && value.message.length > 0;
}

function parseResult(
  data: unknown,
  deviceId: string,
  metric: MetricKey,
): RemoteHistoryResult | undefined {
  if (!isRecord(data) || !isHistorySource(data.source) || !Array.isArray(data.points)) {
    return undefined;
  }
  // The server echoes the request; a mismatch means the body is not ours.
  if (data.deviceId !== deviceId || data.metric !== metric) return undefined;
  const bucketMs = data.bucketMs;
  if (!isFiniteNumber(bucketMs) || !Number.isInteger(bucketMs) || bucketMs <= 0) return undefined;
  const raw: readonly unknown[] = data.points;
  const points: AggregatedPoint[] = [];
  for (const candidate of raw) {
    if (!isAggregatedPoint(candidate)) return undefined;
    points.push({
      timestamp: candidate.timestamp,
      value: candidate.value,
      min: candidate.min,
      max: candidate.max,
      count: candidate.count,
    });
  }
  return { source: data.source, bucketMs, points };
}

/** True for the error `fetch` raises when its AbortSignal fires. */
export function isAbortError(error: unknown): boolean {
  return error instanceof DOMException && error.name === "AbortError";
}

async function readJson(response: Response): Promise<unknown> {
  try {
    return await response.json();
  } catch {
    return undefined;
  }
}

function buildUrl(base: string, deviceId: string, params: Readonly<Record<string, string>>): URL {
  const trimmed = base.replace(/\/+$/, "");
  const url = new URL(`${trimmed}/api/v1/devices/${encodeURIComponent(deviceId)}/telemetry`);
  for (const [key, value] of Object.entries(params)) url.searchParams.set(key, value);
  return url;
}

export async function fetchHistory(
  deviceId: string,
  metric: MetricKey,
  range: TimeRange,
  now: number,
  fetchImpl: typeof fetch = fetch,
  base: string | undefined = backendUrl,
  signal?: AbortSignal,
): Promise<RemoteHistoryResult> {
  if (!base) throw new Error(NO_BACKEND);

  const url = buildUrl(base, deviceId, {
    metric,
    from: String(now - range.durationMs),
    to: String(now),
    buckets: String(range.buckets),
  });

  let response: Response;
  try {
    response = await fetchImpl(url.toString(), { signal });
  } catch (error) {
    if (isAbortError(error)) throw error;
    throw new Error(UNREACHABLE);
  }

  const body = await readJson(response);

  if (!response.ok) {
    if (isRecord(body) && isErrorBody(body.error)) throw new Error(body.error.message);
    throw new Error(`History request failed (${response.status})`);
  }

  if (!isRecord(body)) throw new Error(INVALID_RESPONSE);
  const result = parseResult(body.data, deviceId, metric);
  if (!result) throw new Error(INVALID_RESPONSE);
  return result;
}
