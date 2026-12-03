import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { EventBus } from "@/services/events/eventBus";
import {
  BackendProvisionDriver,
  provisionStageFor,
} from "@/services/provisioning/backendProvisionDriver";
import type { RegisterResult } from "@/services/provisioning/backendProvisioning";
import type { ProvisionJob, ProvisionRequest } from "@/types/device";

const REQUEST: ProvisionRequest = {
  id: "LAG-3092",
  name: "Cold Chain 3092",
  type: "temperature-sensor",
  model: "NX-T100",
  groupId: "grp-ungrouped",
  firmwareVersion: "v2.4.0",
  siteId: "site-lagos",
  location: { lat: 6.5, lng: 3.3, site: "Lagos Hub", city: "Lagos", region: "West Africa" },
};

describe("provisionStageFor", () => {
  it("maps a patch for the device to connecting", () => {
    expect(
      provisionStageFor({ name: "device.patch", payload: { patches: [{ id: "X" }, { id: "LAG-3092" }] } }, "LAG-3092"),
    ).toBe("connecting");
  });
  it("maps device.online for the device to online", () => {
    expect(
      provisionStageFor({ name: "device.online", payload: { deviceId: "LAG-3092", at: 1 } }, "LAG-3092"),
    ).toBe("online");
  });
  it("ignores events for other devices", () => {
    expect(
      provisionStageFor({ name: "device.patch", payload: { patches: [{ id: "X" }] } }, "LAG-3092"),
    ).toBeNull();
    expect(
      provisionStageFor({ name: "device.online", payload: { deviceId: "X", at: 1 } }, "LAG-3092"),
    ).toBeNull();
  });
});

describe("BackendProvisionDriver", () => {
  let bus: EventBus;
  let jobs: ProvisionJob[];
  let register: ReturnType<typeof vi.fn<(r: ProvisionRequest) => Promise<RegisterResult>>>;
  let powerOn: ReturnType<typeof vi.fn<(r: ProvisionRequest) => Promise<void>>>;
  let driver: BackendProvisionDriver;
  let isOnline: ReturnType<typeof vi.fn<(id: string) => boolean>>;

  const stages = (): string[] => jobs.map((job) => job.stage);
  const online = (): void => bus.emit("device.online", { deviceId: "LAG-3092", at: 1 });
  const patch = (): void =>
    bus.emit("device.patch", { patches: [{ id: "LAG-3092", battery: 90 }] });

  beforeEach(() => {
    vi.useFakeTimers();
    bus = new EventBus();
    jobs = [];
    register = vi.fn(async () => ({ kind: "ok" }) as RegisterResult);
    powerOn = vi.fn(async () => undefined);
    isOnline = vi.fn(() => false);
    driver = new BackendProvisionDriver({
      bus,
      isOnline,
      register,
      powerOn,
      onJobUpdate: (job) => jobs.push(job),
      now: () => 1000,
      timeoutMs: 20_000,
    });
  });
  afterEach(() => vi.useRealTimers());

  it("walks every stage and ends online", async () => {
    const done = driver.provision(REQUEST);
    await vi.advanceTimersByTimeAsync(0);
    patch();
    await vi.advanceTimersByTimeAsync(0);
    online();

    expect(await done).toEqual({ kind: "settled" });
    expect(stages()).toEqual([
      "registering",
      "authenticating",
      "configuring",
      "connecting",
      "online",
    ]);
    expect(jobs[0]).toMatchObject({ id: "prov_LAG-3092", startedAt: 1000 });
    expect(register).toHaveBeenCalledTimes(1);
    expect(powerOn).toHaveBeenCalledTimes(1);
    expect(bus.listenerCount()).toBe(0);
  });

  it("does not miss events that arrive during power-on", async () => {
    powerOn.mockImplementation(async () => {
      patch();
      online();
    });
    expect(await driver.provision(REQUEST)).toEqual({ kind: "settled" });
    expect(stages().at(-1)).toBe("online");
  });

  it("goes straight to online when device.online arrives without a patch", async () => {
    const done = driver.provision(REQUEST);
    await vi.advanceTimersByTimeAsync(0);
    online();
    expect(await done).toEqual({ kind: "settled" });
    expect(stages().at(-1)).toBe("online");
  });

  it("fails with a clear message when configuration never arrives (20 s)", async () => {
    const done = driver.provision(REQUEST);
    await vi.advanceTimersByTimeAsync(20_000);
    expect(await done).toEqual({ kind: "settled" });
    const last = jobs.at(-1)!;
    expect(last.stage).toBe("failed");
    expect(last.error).toMatch(/configuration/i);
    expect(bus.listenerCount()).toBe(0);
  });

  it("fails when the device never comes online after configuring", async () => {
    const done = driver.provision(REQUEST);
    await vi.advanceTimersByTimeAsync(0);
    patch();
    await vi.advanceTimersByTimeAsync(20_000);
    await done;
    const last = jobs.at(-1)!;
    expect(last.stage).toBe("failed");
    expect(last.error).toMatch(/online/i);
  });

  it("returns a form error for exists (field id) without power-on", async () => {
    register.mockResolvedValue({ kind: "exists" });
    const result = await driver.provision(REQUEST);
    expect(result).toEqual({
      kind: "formError",
      field: "id",
      message: "LAG-3092 is already registered",
    });
    expect(powerOn).not.toHaveBeenCalled();
    expect(jobs.at(-1)?.stage).toBe("failed");
  });

  it("returns a form error for an invalid registration", async () => {
    register.mockResolvedValue({ kind: "invalid", field: "name", message: "name too long" });
    expect(await driver.provision(REQUEST)).toEqual({
      kind: "formError",
      field: "name",
      message: "name too long",
    });
    expect(powerOn).not.toHaveBeenCalled();
  });

  it("fails the job (not a form error) when registration throws", async () => {
    register.mockRejectedValue(new Error("Could not reach the Nexora backend."));
    expect(await driver.provision(REQUEST)).toEqual({ kind: "settled" });
    expect(jobs.at(-1)).toMatchObject({
      stage: "failed",
      error: "Could not reach the Nexora backend.",
    });
  });

  it("retry after a power-on failure skips registration", async () => {
    powerOn.mockRejectedValueOnce(new Error("Could not reach the emulator."));
    await driver.provision(REQUEST);
    expect(jobs.at(-1)).toMatchObject({ stage: "failed", error: "Could not reach the emulator." });

    jobs.length = 0;
    const retry = driver.provision(REQUEST);
    await vi.advanceTimersByTimeAsync(0);
    online();
    await retry;

    expect(register).toHaveBeenCalledTimes(1);
    expect(powerOn).toHaveBeenCalledTimes(2);
    expect(stages()).toEqual(["authenticating", "configuring", "connecting", "online"]);
  });

  it("goes online without any event when the device is already online (retry after a slow power-on)", async () => {
    isOnline.mockReturnValue(true);
    const result = await driver.provision(REQUEST);
    expect(result).toEqual({ kind: "settled" });
    expect(jobs.at(-1)?.stage).toBe("online");
    expect(bus.listenerCount()).toBe(0);
  });

  it("ignores events for other device ids", async () => {
    const done = driver.provision(REQUEST);
    await vi.advanceTimersByTimeAsync(0);
    bus.emit("device.online", { deviceId: "X", at: 1 });
    bus.emit("device.patch", { patches: [{ id: "X" }] });
    await vi.advanceTimersByTimeAsync(0);
    expect(stages().at(-1)).toBe("configuring");
    await vi.advanceTimersByTimeAsync(20_000);
    await done;
    expect(jobs.at(-1)?.stage).toBe("failed");
  });

  it("registers again when the request changed since the last registration", async () => {
    powerOn.mockRejectedValueOnce(new Error("down"));
    await driver.provision(REQUEST);
    const second = driver.provision({ ...REQUEST, name: "Renamed device" });
    await vi.advanceTimersByTimeAsync(0);
    online();
    await second;
    expect(register).toHaveBeenCalledTimes(2);
  });

  it("can still power on the original request after a changed resubmit is rejected", async () => {
    powerOn.mockRejectedValueOnce(new Error("down"));
    await driver.provision(REQUEST);
    register.mockResolvedValueOnce({ kind: "exists" });
    const changed = await driver.provision({ ...REQUEST, name: "Renamed device" });
    expect(changed).toMatchObject({ kind: "formError", field: "id" });
    if (changed.kind === "formError") expect(changed.message).toMatch(/can't be changed/);

    const original = driver.provision(REQUEST);
    await vi.advanceTimersByTimeAsync(0);
    online();
    await original;
    expect(register).toHaveBeenCalledTimes(2);
    expect(powerOn).toHaveBeenCalledTimes(2);
    expect(jobs.at(-1)?.stage).toBe("online");
  });

  it("forgets the registration once the device is online", async () => {
    isOnline.mockReturnValue(true);
    await driver.provision(REQUEST);
    await driver.provision(REQUEST);
    expect(register).toHaveBeenCalledTimes(2);
  });
});
