import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

/**
 * In backend mode the fleet belongs to the server. The in-browser engine
 * controls must be inert so nothing can replace it with a fabricated fleet or
 * run a second simulator beside the real stream.
 */
describe("platform simulation controls in backend mode", () => {
  beforeEach(() => {
    vi.resetModules();
    vi.stubEnv("NEXT_PUBLIC_NEXORA_BACKEND", "http://backend.test");
  });
  afterEach(() => {
    vi.unstubAllEnvs();
    vi.resetModules();
  });

  it("resetSimulation and startSimulation do nothing", async () => {
    const { simulationEngine } = await import("@/services/simulator/simulationEngine");
    const { useDeviceStore } = await import("@/stores/deviceStore");
    const platform = await import("@/services/platform/platform");
    const reset = vi.spyOn(simulationEngine, "reset");
    const start = vi.spyOn(simulationEngine, "start");
    const before = useDeviceStore.getState().devices;

    platform.resetSimulation();
    platform.startSimulation();

    expect(reset).not.toHaveBeenCalled();
    expect(start).not.toHaveBeenCalled();
    expect(useDeviceStore.getState().devices).toBe(before);
  });

  it("setSimulationScale leaves the server fleet and device count untouched", async () => {
    const { simulationEngine } = await import("@/services/simulator/simulationEngine");
    const { useDeviceStore } = await import("@/stores/deviceStore");
    const { useSimulationStore } = await import("@/stores/simulationStore");
    const platform = await import("@/services/platform/platform");
    const setScale = vi.spyOn(simulationEngine, "setScale");
    const devicesBefore = useDeviceStore.getState().devices;
    const countBefore = useSimulationStore.getState().config.deviceCount;

    platform.setSimulationScale(countBefore + 25);

    expect(setScale).not.toHaveBeenCalled();
    expect(useDeviceStore.getState().devices).toBe(devicesBefore);
    expect(useSimulationStore.getState().config.deviceCount).toBe(countBefore);
  });
});

describe("platform provisioning in backend mode", () => {
  const request = {
    id: "LAG-3092",
    name: "Cold Chain 3092",
    type: "temperature-sensor",
    model: "NX-T100",
    groupId: "",
    firmwareVersion: "v2.4.0",
    siteId: "site-lagos",
    location: { lat: 6.5, lng: 3.3, site: "Lagos Hub", city: "Lagos", region: "West Africa" },
  } as const;

  beforeEach(() => {
    vi.resetModules();
    vi.stubEnv("NEXT_PUBLIC_NEXORA_BACKEND", "http://backend.test");
    vi.stubEnv("NEXT_PUBLIC_NEXORA_EMULATOR", "http://emulator.test");
  });
  afterEach(() => {
    vi.unstubAllEnvs();
    vi.unstubAllGlobals();
    vi.resetModules();
  });

  it("does not require a group", async () => {
    const platform = await import("@/services/platform/platform");
    expect(platform.validateProvisionRequest(request)).toEqual({ valid: true, errors: {} });
  });

  it("registers with the backend, then powers on with the form's siteId", async () => {
    const fetchMock = vi.fn<typeof fetch>(async () =>
      new Response("{}", { status: 201 }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const { eventBus } = await import("@/services/events/eventBus");
    const { useDeviceStore } = await import("@/stores/deviceStore");
    const platform = await import("@/services/platform/platform");

    const done = platform.provisionDevice(request);
    await vi.waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
    eventBus.emit("device.online", { deviceId: "LAG-3092", at: 1 });

    expect(await done).toEqual({ kind: "settled" });
    expect(fetchMock.mock.calls.map(([url]) => url)).toEqual([
      "http://backend.test/api/v1/devices",
      "http://emulator.test/devices",
    ]);
    const emulatorBody = JSON.parse(String(fetchMock.mock.calls[1]![1]?.body));
    expect(emulatorBody.siteId).toBe("site-lagos");
    expect(useDeviceStore.getState().provisionJobs[0]?.stage).toBe("online");
  });

  it("returns a 409 to the caller as an id form error", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response("{}", { status: 409 })),
    );
    const platform = await import("@/services/platform/platform");
    expect(await platform.provisionDevice(request)).toMatchObject({
      kind: "formError",
      field: "id",
    });
  });

  it("adds the device row when the backend announces device.provisioned", async () => {
    vi.doMock("@/services/websocket/realSocket", () => ({
      RealSocket: class {
        connectionState = "disconnected";
        connected = false;
        metrics = { snapshot: () => ({}) };
        connect(): void {}
        disconnect(): void {}
        onStateChange(): () => void {
          return () => {};
        }
      },
    }));
    const { eventBus } = await import("@/services/events/eventBus");
    const { useDeviceStore } = await import("@/stores/deviceStore");
    const { fromBackendView } = await import("@/services/devices/backendView");
    const platform = await import("@/services/platform/platform");
    platform.startPlatform();

    const device = fromBackendView(
      {
        id: "LAG-3092",
        name: "Cold Chain 3092",
        type: "temperature-sensor",
        model: "NX-T100",
        status: "offline",
        location: request.location,
        firmwareVersion: "v2.4.0",
        lastSeen: 0,
        latest: {},
      } as never,
      1,
    );
    eventBus.emit("device.provisioned", { device });

    expect(useDeviceStore.getState().devices.get("LAG-3092")?.name).toBe("Cold Chain 3092");
    platform.stopPlatform();
    vi.doUnmock("@/services/websocket/realSocket");
  });
});
