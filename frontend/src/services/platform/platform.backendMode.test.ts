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
});
