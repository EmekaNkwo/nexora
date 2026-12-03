import { emulatorUrl } from "@/services/websocket/transport";

/**
 * Client for the emulator's fault-injection API (POST-only, JSON bodies).
 *
 * Every call sends `Content-Type: application/json`, which the emulator
 * requires; it also forces a CORS preflight, so other sites cannot trigger
 * faults.
 */

const MAX_ERROR_LENGTH = 200;
const UNREACHABLE =
  "Could not reach the emulator. Check that it is running and try again.";
const NO_EMULATOR =
  "No emulator is configured (NEXT_PUBLIC_NEXORA_EMULATOR is unset).";

async function post(
  path: string,
  body: unknown,
  fetchImpl: typeof fetch,
  base: string | undefined,
): Promise<void> {
  if (!base) throw new Error(NO_EMULATOR);
  const url = `${base.replace(/\/+$/, "")}${path}`;

  let response: Response;
  try {
    response = await fetchImpl(url, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
  } catch {
    throw new Error(UNREACHABLE);
  }
  if (response.ok) return;

  let text = "";
  try {
    text = (await response.text()).trim();
  } catch {
    // Fall through to the status-only message.
  }
  throw new Error(
    text
      ? text.slice(0, MAX_ERROR_LENGTH)
      : `Emulator request failed (${response.status})`,
  );
}

export function setFault(
  deviceId: string,
  active: boolean,
  fetchImpl: typeof fetch = fetch,
  base: string | undefined = emulatorUrl,
): Promise<void> {
  return post(
    `/faults/${encodeURIComponent(deviceId)}`,
    { active },
    fetchImpl,
    base,
  );
}

export function spike(
  deviceId: string,
  fetchImpl: typeof fetch = fetch,
  base: string | undefined = emulatorUrl,
): Promise<void> {
  return post(
    `/faults/${encodeURIComponent(deviceId)}/spike`,
    {},
    fetchImpl,
    base,
  );
}

export function outage(
  seconds: number,
  fetchImpl: typeof fetch = fetch,
  base: string | undefined = emulatorUrl,
): Promise<void> {
  return post("/outage", { seconds }, fetchImpl, base);
}
