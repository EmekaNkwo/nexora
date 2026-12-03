import { describe, expect, it } from "vitest";

import { fromBackendView } from "@/services/devices/backendView";
import type { BackendDeviceView, Device } from "@/types/device";

const view: BackendDeviceView = {
  id: "dev-1",
  name: "Cold Room 1",
  type: "cold-storage-sensor",
  model: "NX-CS40",
  firmwareVersion: "1.2.3",
  location: { lat: 6.5, lng: 3.4, site: "Lagos Cold Storage", city: "Lagos", region: "LA" },
  status: "online",
  lastSeen: 1_700_000_000_000,
  latest: { temperature: 4.2, humidity: 60, battery: 88, signalStrength: -61 },
};

describe("fromBackendView", () => {
  it("maps identity, location and status fields", () => {
    const device = fromBackendView(view, 1_700_000_001_000);
    expect(device.id).toBe("dev-1");
    expect(device.name).toBe("Cold Room 1");
    expect(device.type).toBe("cold-storage-sensor");
    expect(device.model).toBe("NX-CS40");
    expect(device.firmwareVersion).toBe("1.2.3");
    expect(device.location).toEqual(view.location);
    expect(device.status).toBe("online");
    expect(device.lastSeen).toBe(1_700_000_000_000);
  });

  it("derives telemetry, battery and signal from latest", () => {
    const device = fromBackendView(view, 1_700_000_001_000);
    expect(device.telemetry.values.temperature).toBe(4.2);
    expect(device.telemetry.timestamp).toBe(1_700_000_000_000);
    expect(device.battery).toBe(88);
    expect(device.signalStrength).toBe(-61);
  });

  it("fills simulator-only fields with neutral defaults", () => {
    const device = fromBackendView(view, 1_700_000_001_000);
    expect(device.mode).toBe("normal");
    expect(device.actuators).toEqual({ fan: false, calibrating: false });
    expect(device.errorCount).toBe(0);
    expect(device.messageCount).toBe(0);
    expect(device.faulty).toBe(false);
    expect(device.tags).toEqual([]);
    expect(device.healthScore).toBeGreaterThanOrEqual(0);
    expect(device.healthScore).toBeLessThanOrEqual(100);
  });

  it("never returns undefined for required fields when latest is empty", () => {
    const device = fromBackendView({ ...view, latest: {}, lastSeen: 0, status: "offline" }, 5);
    const required: (keyof Device)[] = [
      "id", "name", "type", "model", "status", "location", "groupId", "telemetry",
      "battery", "signalStrength", "firmwareVersion", "lastSeen", "healthScore",
      "createdAt", "mode", "actuators", "errorCount", "messageCount", "tags", "faulty",
    ];
    for (const key of required) expect(device[key], key).not.toBeUndefined();
    expect(Number.isFinite(device.battery)).toBe(true);
    expect(Number.isFinite(device.signalStrength)).toBe(true);
    expect(device.healthScore).toBeLessThan(100);
  });

  it("does not mutate its input", () => {
    const copy = JSON.parse(JSON.stringify(view));
    fromBackendView(view, 1);
    expect(view).toEqual(copy);
  });
});
