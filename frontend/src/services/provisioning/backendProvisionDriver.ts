import { EventBus, eventBus as defaultBus } from "@/services/events/eventBus";
import type { RegisterResult } from "@/services/provisioning/backendProvisioning";
import type { DevicePatch, ProvisionJob, ProvisionRequest, ProvisionStage } from "@/types/device";
import type { Unsubscribe } from "@/types/events";

/** The bus events that prove how far a provisioned device has got. */
export type ProvisionEvent =
  | { readonly name: "device.patch"; readonly payload: { readonly patches: readonly DevicePatch[] } }
  | { readonly name: "device.online"; readonly payload: { readonly deviceId: string; readonly at: number } };

/**
 * Pure reducer: the stage an event proves the device has reached, or null if
 * it says nothing about this device. A patch means the device is reporting its
 * configuration (so it is now connecting); `device.online` means done.
 */
export function provisionStageFor(event: ProvisionEvent, id: string): ProvisionStage | null {
  if (event.name === "device.online") {
    return event.payload.deviceId === id ? "online" : null;
  }
  return event.payload.patches.some((patch) => patch.id === id) ? "connecting" : null;
}

/** Outcome handed back to the dialog. A failure with a field is a form error. */
export type ProvisionOutcome =
  | { readonly ok: true }
  | { readonly ok: false; readonly field: string; readonly message: string };

export interface BackendProvisionDriverOptions {
  readonly bus?: EventBus;
  readonly register: (request: ProvisionRequest) => Promise<RegisterResult>;
  readonly powerOn: (request: ProvisionRequest) => Promise<void>;
  readonly onJobUpdate: (job: ProvisionJob) => void;
  readonly now?: () => number;
  /** Per-wait timeout; the spec says 20 s. */
  readonly timeoutMs?: number;
}

const DEFAULT_TIMEOUT_MS = 20_000;
const RANK: Readonly<Record<string, number>> = { connecting: 1, online: 2 };

function messageOf(error: unknown): string {
  return error instanceof Error && error.message ? error.message : "Provisioning failed";
}

/**
 * Drives backend-mode provisioning: register, power on, then follow real
 * events until the device is online. Registration 400/409 are returned as
 * form errors; every other problem fails the job with a message.
 */
export class BackendProvisionDriver {
  private readonly bus: EventBus;
  private readonly now: () => number;
  private readonly timeoutMs: number;
  private readonly registered = new Set<string>();

  constructor(private readonly options: BackendProvisionDriverOptions) {
    this.bus = options.bus ?? defaultBus;
    this.now = options.now ?? (() => Date.now());
    this.timeoutMs = options.timeoutMs ?? DEFAULT_TIMEOUT_MS;
  }

  async provision(request: ProvisionRequest): Promise<ProvisionOutcome> {
    const startedAt = this.now();
    const publish = (stage: ProvisionStage, error?: string): void =>
      this.options.onJobUpdate({
        id: `prov_${request.id}`,
        request,
        stage,
        startedAt,
        ...(error === undefined ? {} : { error }),
      });
    const fail = (error: unknown): ProvisionOutcome => {
      publish("failed", messageOf(error));
      return { ok: true };
    };

    // Listen before powering on so no event can slip between the POST and the wait.
    const waiter = this.watch(request.id);
    try {
      if (!this.registered.has(request.id)) {
        publish("registering");
        let result: RegisterResult;
        try {
          result = await this.options.register(request);
        } catch (error) {
          return fail(error);
        }
        if (result.kind === "exists") {
          const message = `${request.id} is already registered`;
          publish("failed", message);
          return { ok: false, field: "id", message };
        }
        if (result.kind === "invalid") {
          publish("failed", result.message);
          return { ok: false, field: result.field, message: result.message };
        }
        this.registered.add(request.id);
      }

      publish("authenticating");
      try {
        await this.options.powerOn(request);
      } catch (error) {
        return fail(error);
      }

      publish("configuring");
      if (!(await waiter.reached(1, this.timeoutMs))) {
        return fail(new Error("The device did not report its configuration in time. Try again."));
      }
      publish("connecting");
      if (!(await waiter.reached(2, this.timeoutMs))) {
        return fail(new Error("The device did not come online in time. Try again."));
      }
      publish("online");
      return { ok: true };
    } finally {
      waiter.dispose();
    }
  }

  /** Tracks the furthest stage seen for `id` and lets callers await a rank. */
  private watch(id: string): { reached: (rank: number, timeoutMs: number) => Promise<boolean>; dispose: () => void } {
    let best = 0;
    const pending = new Set<() => void>();
    const record = (event: ProvisionEvent): void => {
      const stage = provisionStageFor(event, id);
      const rank = stage ? (RANK[stage] ?? 0) : 0;
      if (rank > best) {
        best = rank;
        for (const wake of [...pending]) wake();
      }
    };
    const unsubscribers: Unsubscribe[] = [
      this.bus.on("device.patch", (payload) => record({ name: "device.patch", payload })),
      this.bus.on("device.online", (payload) => record({ name: "device.online", payload })),
    ];

    return {
      reached: (rank, timeoutMs) =>
        new Promise<boolean>((resolve) => {
          if (best >= rank) return resolve(true);
          const timer = setTimeout(() => {
            pending.delete(check);
            resolve(false);
          }, timeoutMs);
          const check = (): void => {
            if (best < rank) return;
            clearTimeout(timer);
            pending.delete(check);
            resolve(true);
          };
          pending.add(check);
        }),
      dispose: () => {
        for (const unsubscribe of unsubscribers) unsubscribe();
        pending.clear();
      },
    };
  }
}
