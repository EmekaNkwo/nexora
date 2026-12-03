import type { TelemetrySeries } from "@/services/telemetry/backendSeries";
import type { HistorySource } from "@/services/telemetry/remoteHistory";

const SOURCE_LABELS: Readonly<Record<HistorySource, string>> = {
  raw: "raw samples",
  "1m": "1-minute rollups",
  "1h": "1-hour rollups",
};

/** Panel footer content in backend mode: only what is known once data has loaded. */
export function BackendFooter({ series }: { readonly series: TelemetrySeries }) {
  if (series.status !== "ready") return null;
  const { count } = series.stats;
  return (
    <>
      <span>
        {count} sample{count === 1 ? "" : "s"}
        {series.source ? ` · ${SOURCE_LABELS[series.source]}` : ""}
      </span>
      {series.refreshError ? (
        <span className="text-status-warning/90">
          Showing last loaded history — refresh failed: {series.refreshError}
        </span>
      ) : null}
    </>
  );
}
