import type { Device, BackendDeviceView } from "@/types/device";
import { DEVICE_TYPE_DESCRIPTORS } from "@/types/device";
import { calculateHealthScore } from "@/utils/calculations/health";

/** Group assigned to backend devices until the backend models groups. */
const DEFAULT_GROUP_ID = "grp-ungrouped";
const DEFAULT_BATTERY = 100;
const DEFAULT_SIGNAL_DBM = -70;

/**
 * Maps the Go backend's device view onto the store's `Device`.
 *
 * Pure: `now` is passed in so the result (including the health score's
 * staleness term) is deterministic. Fields the backend does not model
 * (actuators, mode, error counts, tags) get neutral defaults.
 */
export function fromBackendView(view: BackendDeviceView, now: number): Device {
  const battery = view.latest.battery ?? DEFAULT_BATTERY;
  const signalStrength = view.latest.signalStrength ?? DEFAULT_SIGNAL_DBM;
  const mainsPowered = DEVICE_TYPE_DESCRIPTORS[view.type]?.mainsPowered ?? false;

  const healthScore = calculateHealthScore({
    status: view.status,
    battery,
    signalStrength,
    mainsPowered,
    telemetryInstability: 0,
    errorCount: 0,
    messageCount: 0,
    activeAlerts: 0,
    criticalAlerts: 0,
    msSinceLastSeen: view.lastSeen > 0 ? Math.max(0, now - view.lastSeen) : 0,
  });

  return {
    id: view.id,
    name: view.name,
    type: view.type,
    model: view.model,
    status: view.status,
    location: { ...view.location },
    groupId: DEFAULT_GROUP_ID,
    telemetry: { timestamp: view.lastSeen, values: { ...view.latest } },
    battery,
    signalStrength,
    firmwareVersion: view.firmwareVersion,
    lastSeen: view.lastSeen,
    healthScore,
    createdAt: view.lastSeen,
    mode: "normal",
    actuators: { fan: false, calibrating: false },
    errorCount: 0,
    messageCount: 0,
    tags: [],
    faulty: false,
  };
}
