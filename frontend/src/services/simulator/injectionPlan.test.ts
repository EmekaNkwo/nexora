import { describe, expect, it, vi } from "vitest";

import {
  describeInjectionResult,
  planInjection,
  runInjection,
  type EmulatorClient,
  type InjectionCandidate,
} from "@/services/simulator/injectionPlan";
import type { DeviceStatus } from "@/types/device";
import type { MetricValues } from "@/types/telemetry";

function device(
  id: string,
  values: MetricValues,
  status: DeviceStatus = "online",
): InjectionCandidate {
  return { id, status, telemetry: { timestamp: 1, values } };
}

const FLEET: readonly InjectionCandidate[] = [
  device("OFF-1", { temperature: 20, battery: 50 }, "offline"),
  device("PLAIN-1", { humidity: 40 }),
  device("TEMP-1", { temperature: 21 }),
  device("BAT-1", { battery: 80 }),
  device("BOTH-1", { temperature: 22, battery: 70 }),
];

describe("planInjection", () => {
  it("temperature-spike spikes the first online device with a temperature metric", () => {
    expect(planInjection("temperature-spike", FLEET)).toEqual({
      call: "spike",
      deviceId: "TEMP-1",
    });
  });

  it("battery-failure sets a fault on the first online device with a battery metric", () => {
    expect(planInjection("battery-failure", FLEET)).toEqual({
      call: "setFault",
      deviceId: "BAT-1",
    });
  });

  it("firmware-failure sets a fault on the first online device", () => {
    expect(planInjection("firmware-failure", FLEET)).toEqual({
      call: "setFault",
      deviceId: "PLAIN-1",
    });
  });

  it("network-outage calls outage with 45 seconds", () => {
    expect(planInjection("network-outage", [])).toEqual({
      call: "outage",
      seconds: 45,
    });
  });

  it("device-offline is unsupported", () => {
    expect(planInjection("device-offline", FLEET)).toEqual({
      unsupported: "Not available with the backend yet",
    });
  });

  it("reports when no online device has the needed metric", () => {
    const plan = planInjection("battery-failure", [
      device("T", { temperature: 1 }),
      device("B", { battery: 5 }, "offline"),
    ]);
    expect(plan).toEqual({
      unsupported: "No online device reports a battery metric",
    });
    expect(planInjection("temperature-spike", [])).toEqual({
      unsupported: "No online device reports a temperature metric",
    });
    expect(planInjection("firmware-failure", [])).toEqual({
      unsupported: "No online device available",
    });
  });

  it("does not mutate its input", () => {
    const copy = [...FLEET];
    planInjection("temperature-spike", FLEET);
    expect(FLEET).toEqual(copy);
  });
});

describe("describeInjectionResult", () => {
  it("describes success per call", () => {
    expect(
      describeInjectionResult(
        "temperature-spike",
        { call: "spike", deviceId: "T-1" },
        undefined,
      ),
    ).toEqual({
      status: "success",
      message: "Temperature spike queued on T-1.",
    });
    expect(
      describeInjectionResult(
        "battery-failure",
        { call: "setFault", deviceId: "B-1" },
        undefined,
      ),
    ).toEqual({
      status: "success",
      message: "Battery failure started on B-1.",
    });
    expect(
      describeInjectionResult(
        "network-outage",
        { call: "outage", seconds: 45 },
        undefined,
      ),
    ).toEqual({
      status: "success",
      message:
        "Network outage started: all emulated devices drop for 45 seconds.",
    });
  });

  it("describes unsupported plans as errors", () => {
    expect(
      describeInjectionResult(
        "device-offline",
        { unsupported: "Nope" },
        undefined,
      ),
    ).toEqual({
      status: "error",
      message: "Nope",
    });
  });

  it("describes call failures with the error message", () => {
    expect(
      describeInjectionResult(
        "temperature-spike",
        { call: "spike", deviceId: "T-1" },
        new Error("boom"),
      ),
    ).toEqual({ status: "error", message: "Temperature spike failed: boom" });
  });
});

describe("runInjection", () => {
  function client(): EmulatorClient {
    return {
      setFault: vi.fn(async () => undefined),
      spike: vi.fn(async () => undefined),
      outage: vi.fn(async () => undefined),
    };
  }

  it("dispatches the planned call and reports success", async () => {
    const c = client();
    const result = await runInjection("temperature-spike", FLEET, c);
    expect(c.spike).toHaveBeenCalledWith("TEMP-1");
    expect(result.status).toBe("success");
    const bat = await runInjection("battery-failure", FLEET, c);
    expect(c.setFault).toHaveBeenCalledWith("BAT-1", true);
    expect(bat.status).toBe("success");
    await runInjection("network-outage", FLEET, c);
    expect(c.outage).toHaveBeenCalledWith(45);
  });

  it("reports client failures without throwing", async () => {
    const c = {
      ...client(),
      spike: vi.fn(async () => {
        throw new Error("down");
      }),
    };
    const result = await runInjection("temperature-spike", FLEET, c);
    expect(result).toEqual({
      status: "error",
      message: "Temperature spike failed: down",
    });
  });

  it("makes no call for unsupported plans", async () => {
    const c = client();
    const result = await runInjection("device-offline", FLEET, c);
    expect(result.status).toBe("error");
    expect(c.spike).not.toHaveBeenCalled();
    expect(c.setFault).not.toHaveBeenCalled();
    expect(c.outage).not.toHaveBeenCalled();
  });
});
