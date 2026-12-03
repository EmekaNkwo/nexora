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

/**
 * Outcome handed back to the dialog. `settled` means the flow ended and the
 * job carries the result (online or failed); `formError` means registration
 * was rejected and the dialog should mark the field.
 */
export type ProvisionOutcome =
  | { readonly kind: "settled" }
  | { readonly kind: "formError"; readonly field: string; readonly message: string };

export interface BackendProvisionDriverOptions {
  readonly bus?: EventBus;
  readonly register: (request: ProvisionRequest) => Promise<RegisterResult>;
  readonly powerOn: (request: ProvisionRequest) => Promise<void>;
  /** True when the device is already online, e.g. a retry after a slow power-on. */
  readonly isOnline?: (id: string) => boolean;
  readonly onJobUpdate: (job: ProvisionJob) => void;
  readonly now?: () => number;
  /** Per-wait timeout; the spec says 20 s. */
  readonly timeoutMs?: number;
}

const DEFAULT_TIMEOUT_MS = 20_000;
const RANK: Readonly<Record<string, number>> = { connecting: 1, online: 2 };

function signatureOf(request: ProvisionRequest): string {
  return JSON.stringify([
    request.name,
    request.type,
    request.model,
    request.firmwareVersion,
    request.siteId,
    request.location,
  ]);
}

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
  /** Registered ids with the request they were registered with. */
  private readonly registered = new Map<string, string>();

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
      return { kind: "settled" };
    };

    // Listen before powering on so no event can slip between the POST and the wait.
    const waiter = this.watch(request.id);
    try {
      // A changed request must register again rather than silently keep the
      // backend's stale name/location. The earlier registration is kept, so
      // reverting to the original details can still power the device on.
      const earlier = this.registered.get(request.id);
      if (earlier !== signatureOf(request)) {
        publish("registering");
        let result: RegisterResult;
        try {
          result = await this.options.register(request);
        } catch (error) {
          return fail(error);
        }
        // A 409 after a lost registration response also lands here: the
        // operator sees "already registered" and must pick another id.
        if (result.kind === "exists") {
          const message =
            earlier === undefined
              ? `${request.id} is already registered`
              : `${request.id} is already registered; its details can't be changed. Restore them to retry, or use a new ID.`;
          publish("failed", message);
          return { kind: "formError", field: "id", message };
        }
        if (result.kind === "invalid") {
          publish("failed", result.message);
          return { kind: "formError", field: result.field, message: result.message };
        }
        this.registered.set(request.id, signatureOf(request));
      }

      publish("authenticating");
      try {
        await this.options.powerOn(request);
      } catch (error) {
        return fail(error);
      }

      if (this.options.isOnline?.(request.id)) {
        this.registered.delete(request.id);
        publish("online");
        return { kind: "settled" };
      }

      publish("configuring");
      if (!(await waiter.reached(1, this.timeoutMs))) {
        return fail(new Error("The device did not report its configuration in time. Try again."));
      }
      publish("connecting");
      if (!(await waiter.reached(2, this.timeoutMs))) {
        return fail(new Error("The device did not come online in time. Try again."));
      }
      this.registered.delete(request.id);
      publish("online");
      return { kind: "settled" };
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
