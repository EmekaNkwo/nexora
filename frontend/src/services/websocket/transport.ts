import type { TransportMetrics } from "@/services/websocket/transportMetrics";

export type SocketState = "disconnected" | "connecting" | "connected";

/** What the platform needs from a socket, whether simulated or real. */
export interface Transport {
  readonly connectionState: SocketState;
  readonly connected: boolean;
  readonly metrics: TransportMetrics;
  connect(): void;
  disconnect(reason?: string): void;
  onStateChange(listener: (state: SocketState) => void): () => void;
}

/**
 * Read as a direct property access so Next.js can inline it at build time;
 * `process.env[name]` would not be replaced in the browser bundle.
 */
const rawBackend = process.env.NEXT_PUBLIC_NEXORA_BACKEND?.trim();

/** Base URL of the Go backend, or `undefined` to run the in-browser simulator. */
export const backendUrl: string | undefined = rawBackend ? rawBackend : undefined;

const rawEmulator = process.env.NEXT_PUBLIC_NEXORA_EMULATOR?.trim();

/** Base URL of the emulator's fault-injection API, or `undefined` when not configured. */
export const emulatorUrl: string | undefined = rawEmulator ? rawEmulator : undefined;

export function isBackendMode(): boolean {
  return backendUrl !== undefined;
}

/** `http(s)://host` → `ws(s)://host/ws`. Already-ws URLs pass through. */
export function toWebSocketUrl(base: string): string {
  const trimmed = base.replace(/\/+$/, "");
  return `${trimmed.replace(/^http/i, "ws")}/ws`;
}
