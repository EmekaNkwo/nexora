import * as emulatorControl from "@/services/simulator/emulatorControl";
import type { Device } from "@/types/device";
import type { FailureKind } from "@/types/simulation";
import type { MetricKey } from "@/types/telemetry";

/**
 * Backend-mode failure injection: pure planning, wording and orchestration
 * around the emulator control API. The panel only renders what comes back.
 */

export type InjectionCandidate = Pick<Device, "id" | "status" | "telemetry">;

export type InjectionPlan =
  | { readonly call: "spike"; readonly deviceId: string }
  | { readonly call: "setFault"; readonly deviceId: string }
  | { readonly call: "outage"; readonly seconds: number }
  | { readonly unsupported: string };

export interface InjectionFeedback {
  readonly status: "success" | "error";
  readonly message: string;
}

export interface EmulatorClient {
  readonly setFault: (deviceId: string, active: boolean) => Promise<void>;
  readonly spike: (deviceId: string) => Promise<void>;
  readonly outage: (seconds: number) => Promise<void>;
}

export const OUTAGE_SECONDS = 45;
export const DEVICE_OFFLINE_UNSUPPORTED = "Not available with the backend yet";

const FAILURE_NAMES: Readonly<Record<FailureKind, string>> = {
  "device-offline": "Device offline",
  "temperature-spike": "Temperature spike",
  "battery-failure": "Battery failure",
  "network-outage": "Network outage",
  "firmware-failure": "Firmware failure",
};

const defaultClient: EmulatorClient = {
  setFault: (id, active) => emulatorControl.setFault(id, active),
  spike: (id) => emulatorControl.spike(id),
  outage: (seconds) => emulatorControl.outage(seconds),
};

function firstOnline(
  devices: readonly InjectionCandidate[],
  metric?: MetricKey,
): InjectionCandidate | undefined {
  return devices.find(
    (d) =>
      d.status === "online" &&
      (metric === undefined || typeof d.telemetry.values[metric] === "number"),
  );
}

/** Whether the control API can reproduce this failure at all. */
export function isInjectionSupported(kind: FailureKind): boolean {
  return kind !== "device-offline";
}

export function planInjection(
  kind: FailureKind,
  devices: readonly InjectionCandidate[],
): InjectionPlan {
  switch (kind) {
    case "device-offline":
      return { unsupported: DEVICE_OFFLINE_UNSUPPORTED };
    case "network-outage":
      return { call: "outage", seconds: OUTAGE_SECONDS };
    case "temperature-spike": {
      const target = firstOnline(devices, "temperature");
      return target
        ? { call: "spike", deviceId: target.id }
        : { unsupported: "No online device reports a temperature metric" };
    }
    case "battery-failure": {
      const target = firstOnline(devices, "battery");
      return target
        ? { call: "setFault", deviceId: target.id }
        : { unsupported: "No online device reports a battery metric" };
    }
    case "firmware-failure": {
      const target = firstOnline(devices);
      return target
        ? { call: "setFault", deviceId: target.id }
        : { unsupported: "No online device available" };
    }
  }
}

/** Wording for a finished injection; `error` is set when the call failed. */
export function describeInjectionResult(
  kind: FailureKind,
  plan: InjectionPlan,
  error: Error | undefined,
): InjectionFeedback {
  if ("unsupported" in plan)
    return { status: "error", message: plan.unsupported };
  const name = FAILURE_NAMES[kind];
  if (error)
    return { status: "error", message: `${name} failed: ${error.message}` };
  switch (plan.call) {
    case "spike":
      return {
        status: "success",
        message: `${name} queued on ${plan.deviceId}.`,
      };
    case "setFault":
      return {
        status: "success",
        message: `${name} started on ${plan.deviceId}.`,
      };
    case "outage":
      return {
        status: "success",
        message: `${name} started: all emulated devices drop for ${plan.seconds} seconds.`,
      };
  }
}

function execute(
  plan: Exclude<InjectionPlan, { unsupported: string }>,
  client: EmulatorClient,
): Promise<void> {
  switch (plan.call) {
    case "spike":
      return client.spike(plan.deviceId);
    case "setFault":
      return client.setFault(plan.deviceId, true);
    case "outage":
      return client.outage(plan.seconds);
  }
}

/** Plans, performs and describes one injection. Never throws. */
export async function runInjection(
  kind: FailureKind,
  devices: readonly InjectionCandidate[],
  client: EmulatorClient = defaultClient,
): Promise<InjectionFeedback> {
  const plan = planInjection(kind, devices);
  if ("unsupported" in plan)
    return describeInjectionResult(kind, plan, undefined);
  try {
    await execute(plan, client);
    return describeInjectionResult(kind, plan, undefined);
  } catch (error) {
    return describeInjectionResult(
      kind,
      plan,
      error instanceof Error ? error : new Error("Unknown error"),
    );
  }
}
