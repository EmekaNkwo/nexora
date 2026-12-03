import { isRecord } from "@/services/websocket/eventGuards";
import { backendUrl, emulatorUrl } from "@/services/websocket/transport";
import type { ProvisionRequest } from "@/types/device";

/**
 * Clients for backend-mode provisioning: register the device with the Go
 * backend, then power it on in the emulator. Pure and injectable (`fetchImpl`,
 * `base`) so they are tested without a network.
 */

export type RegisterResult =
  | { readonly kind: "ok" }
  | { readonly kind: "exists" }
  | { readonly kind: "invalid"; readonly field: string; readonly message: string };

/** Form field used when the backend rejects a request without a usable field. */
export const FORM_LEVEL_FIELD = "form";

const MAX_MESSAGE_LENGTH = 200;
const BACKEND_UNREACHABLE =
  "Could not reach the Nexora backend. Check your connection and try again.";
const NO_BACKEND = "No Nexora backend is configured (NEXT_PUBLIC_NEXORA_BACKEND is unset).";
const EMULATOR_UNREACHABLE =
  "Could not reach the emulator. Check that it is running and try again.";
const NO_EMULATOR = "No emulator is configured (NEXT_PUBLIC_NEXORA_EMULATOR is unset).";
const NO_SITE = "A deployment site is required to power the device on.";

const FORM_FIELDS: readonly string[] = ["id", "name", "type", "model", "firmwareVersion"];
const LOCATION_FIELDS: readonly string[] = ["lat", "lng", "site", "city", "region"];

/** Maps a backend JSON field name onto the dialog's form field. */
function toFormField(field: unknown): string {
  if (typeof field !== "string") return FORM_LEVEL_FIELD;
  if (FORM_FIELDS.includes(field)) return field;
  const leaf = field.split(".").at(-1) ?? "";
  if (field.startsWith("location") || LOCATION_FIELDS.includes(leaf)) return "location";
  return FORM_LEVEL_FIELD;
}

function joinUrl(base: string, path: string): string {
  return `${base.replace(/\/+$/, "")}${path}`;
}

async function readJson(response: Response): Promise<unknown> {
  try {
    return await response.json();
  } catch {
    return undefined;
  }
}

function errorOf(body: unknown): { message?: string; field?: unknown } {
  if (!isRecord(body) || !isRecord(body.error)) return {};
  const { message, field } = body.error;
  return {
    message: typeof message === "string" && message.length > 0 ? message : undefined,
    field,
  };
}

export async function registerDevice(
  request: ProvisionRequest,
  fetchImpl: typeof fetch = fetch,
  base: string | undefined = backendUrl,
): Promise<RegisterResult> {
  if (!base) throw new Error(NO_BACKEND);

  let response: Response;
  try {
    response = await fetchImpl(joinUrl(base, "/api/v1/devices"), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        id: request.id,
        name: request.name,
        type: request.type,
        model: request.model,
        firmwareVersion: request.firmwareVersion,
        location: {
          lat: request.location.lat,
          lng: request.location.lng,
          site: request.location.site,
          city: request.location.city,
          region: request.location.region,
        },
      }),
    });
  } catch {
    throw new Error(BACKEND_UNREACHABLE);
  }

  if (response.status === 201) return { kind: "ok" };
  if (response.status === 409) return { kind: "exists" };

  const { message, field } = errorOf(await readJson(response));
  if (response.status === 400) {
    // The backend formats messages as "<field>: <reason>"; the field is
    // already shown next to the input, so keep only the reason.
    const prefix = typeof field === "string" ? `${field}: ` : "";
    const reason = message?.startsWith(prefix) ? message.slice(prefix.length) : message;
    return {
      kind: "invalid",
      field: toFormField(field),
      message: (reason || "The backend rejected this device.").slice(0, MAX_MESSAGE_LENGTH),
    };
  }
  throw new Error(message?.slice(0, MAX_MESSAGE_LENGTH) ?? `Registration failed (${response.status})`);
}

/**
 * Powers the device on in the emulator. A 409 means it is already running
 * (for example a retry after the power-on succeeded but the device was slow),
 * which is the state we want, so it counts as success.
 */
export async function powerOnDevice(
  request: ProvisionRequest,
  fetchImpl: typeof fetch = fetch,
  base: string | undefined = emulatorUrl,
): Promise<void> {
  if (!base) throw new Error(NO_EMULATOR);
  if (!request.siteId) throw new Error(NO_SITE);

  let response: Response;
  try {
    response = await fetchImpl(joinUrl(base, "/devices"), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        id: request.id,
        type: request.type,
        model: request.model,
        firmwareVersion: request.firmwareVersion,
        siteId: request.siteId,
      }),
    });
  } catch {
    throw new Error(EMULATOR_UNREACHABLE);
  }

  if (response.ok || response.status === 409) return;

  let text = "";
  try {
    text = (await response.text()).trim();
  } catch {
    // Fall through to the status-only message.
  }
  throw new Error(
    text ? text.slice(0, MAX_MESSAGE_LENGTH) : `Emulator request failed (${response.status})`,
  );
}
