import { EventBus, eventBus as defaultBus } from "@/services/events/eventBus";
import {
  emitParsed,
  isFiniteNumber,
  isRecord,
  parseEvent,
} from "@/services/websocket/eventGuards";
import type { SocketState, Transport } from "@/services/websocket/transport";
import { TransportMetrics } from "@/services/websocket/transportMetrics";

export interface RealSocketOptions {
  readonly url: string;
  readonly bus?: EventBus;
  readonly WebSocketImpl?: typeof WebSocket;
  /** Jitter source in [0, 1); injectable for deterministic tests. */
  readonly random?: () => number;
  readonly maxBackoffMs?: number;
}

const BASE_BACKOFF_MS = 500;
const DEFAULT_MAX_BACKOFF_MS = 15_000;

/** An envelope whose shape (but not yet its payload) has been verified. */
interface WireEnvelope {
  readonly name: string;
  readonly payload: unknown;
  readonly at: number;
  readonly seq: number;
}

function parseEnvelope(raw: unknown): WireEnvelope | null {
  if (typeof raw !== "string") return null;
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return null;
  }
  if (!isRecord(parsed)) return null;
  const { name, payload, at, seq } = parsed;
  if (typeof name !== "string") return null;
  if (!isFiniteNumber(at) || !isFiniteNumber(seq)) return null;
  return { name, payload, at, seq };
}

/**
 * Transport over a real WebSocket to the Go backend.
 *
 * Wire contract: every text message is a `{name, payload, at, seq}` envelope.
 * The first is a `stream.snapshot`; later ones carry contiguous `seq`. A gap
 * means messages were lost, so the connection is dropped and re-established —
 * the fresh snapshot resynchronises state, which is simpler and safer than
 * trying to repair a partial stream.
 */
export class RealSocket implements Transport {
  readonly metrics = new TransportMetrics();

  private readonly url: string;
  private readonly bus: EventBus;
  private readonly WebSocketImpl: typeof WebSocket | undefined;
  private readonly random: () => number;
  private readonly maxBackoffMs: number;
  private readonly stateListeners = new Set<(state: SocketState) => void>();

  private state: SocketState = "disconnected";
  private ws: WebSocket | null = null;
  private lastSeq = 0;
  private attempt = 0;
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private stopped = true;

  constructor(options: RealSocketOptions) {
    this.url = options.url;
    this.bus = options.bus ?? defaultBus;
    this.WebSocketImpl = options.WebSocketImpl;
    this.random = options.random ?? Math.random;
    this.maxBackoffMs = options.maxBackoffMs ?? DEFAULT_MAX_BACKOFF_MS;
  }

  get connectionState(): SocketState {
    return this.state;
  }

  get connected(): boolean {
    return this.state === "connected";
  }

  onStateChange(listener: (state: SocketState) => void): () => void {
    this.stateListeners.add(listener);
    return () => {
      this.stateListeners.delete(listener);
    };
  }

  connect(): void {
    this.stopped = false;
    if (this.state !== "disconnected" || this.reconnectTimer !== null) return;
    this.open();
  }

  disconnect(reason = "client closed"): void {
    this.stopped = true;
    this.clearReconnectTimer();
    this.discardSocket();
    if (this.state === "disconnected") return;
    this.markDisconnected(reason);
  }

  private open(): void {
    const Impl = this.WebSocketImpl ?? globalThis.WebSocket;
    this.lastSeq = 0;
    this.setState("connecting");

    let ws: WebSocket;
    try {
      ws = new Impl(this.url);
    } catch {
      this.markDisconnected("connect failed");
      this.scheduleReconnect();
      return;
    }
    this.ws = ws;

    // Handlers ignore events from a socket that has since been replaced.
    ws.addEventListener("open", () => {
      if (this.ws !== ws) return;
      this.setState("connected");
      this.metrics.setConnected(true);
      this.bus.emit("socket.connected", { at: Date.now() });
    });
    ws.addEventListener("message", (event: MessageEvent) => {
      if (this.ws !== ws) return;
      this.handleMessage(event.data);
    });
    ws.addEventListener("close", () => {
      if (this.ws !== ws) return;
      this.ws = null;
      this.markDisconnected("connection closed");
      this.scheduleReconnect();
    });
  }

  private handleMessage(data: unknown): void {
    const envelope = parseEnvelope(data);
    const event = envelope ? parseEvent(envelope.name, envelope.payload) : null;
    if (!envelope || !event) {
      this.metrics.recordDrop();
      // lastSeq is deliberately not advanced for a dropped non-snapshot: the
      // lost event means local state may be stale, so the next frame shows up
      // as a sequence gap and forces a resync. A bad snapshot leaves us
      // without a baseline, so start over immediately.
      if (envelope?.name === "stream.snapshot") this.resync("invalid snapshot");
      return;
    }

    if (event.name === "stream.snapshot") {
      this.lastSeq = envelope.seq;
      this.attempt = 0;
    } else {
      if (this.lastSeq !== 0 && envelope.seq !== this.lastSeq + 1) {
        this.metrics.recordDrop();
        this.resync("sequence gap");
        return;
      }
      this.lastSeq = envelope.seq;
    }

    const now = Date.now();
    this.metrics.recordLatency(Math.max(0, now - envelope.at), now);
    if (event.name === "device.telemetry.batch") {
      this.metrics.recordFrames(event.payload.frames.length, now);
    } else {
      this.metrics.recordEvent(now);
    }
    emitParsed(this.bus, event);
  }

  /** Drops the current connection and reconnects for a fresh snapshot. */
  private resync(reason: string): void {
    this.discardSocket();
    this.markDisconnected(reason);
    this.scheduleReconnect();
  }

  private discardSocket(): void {
    const ws = this.ws;
    this.ws = null;
    if (ws) ws.close();
  }

  private markDisconnected(reason: string): void {
    const wasConnected = this.state === "connected";
    this.setState("disconnected");
    this.metrics.setConnected(false);
    if (wasConnected) {
      this.bus.emit("socket.disconnected", { at: Date.now(), reason });
    }
  }

  private scheduleReconnect(): void {
    if (this.stopped || this.reconnectTimer !== null) return;
    const base = Math.min(this.maxBackoffMs, BASE_BACKOFF_MS * 2 ** this.attempt);
    const delay = base * (0.5 + this.random());
    this.attempt += 1;
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      if (!this.stopped && this.state === "disconnected") this.open();
    }, delay);
  }

  private clearReconnectTimer(): void {
    if (this.reconnectTimer !== null) clearTimeout(this.reconnectTimer);
    this.reconnectTimer = null;
  }

  private setState(state: SocketState): void {
    if (this.state === state) return;
    this.state = state;
    for (const listener of [...this.stateListeners]) listener(state);
  }
}
