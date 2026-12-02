import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { EventBus } from "@/services/events/eventBus";
import { RealSocket } from "@/services/websocket/realSocket";

type Handler = (event: { data?: unknown }) => void;

class FakeWebSocket {
  static instances: FakeWebSocket[] = [];
  readonly url: string;
  closed = false;
  private readonly handlers = new Map<string, Handler[]>();

  constructor(url: string) {
    this.url = url;
    FakeWebSocket.instances.push(this);
  }

  addEventListener(type: string, handler: Handler): void {
    this.handlers.set(type, [...(this.handlers.get(type) ?? []), handler]);
  }

  close(): void {
    this.closed = true;
    this.fire("close", {});
  }

  fire(type: string, event: { data?: unknown }): void {
    for (const handler of this.handlers.get(type) ?? []) handler(event);
  }

  open(): void {
    this.fire("open", {});
  }

  message(data: unknown): void {
    this.fire("message", { data: typeof data === "string" ? data : JSON.stringify(data) });
  }
}

const envelope = (name: string, payload: object, seq: number, at = Date.now()) => ({
  name,
  payload,
  at,
  seq,
});

function setup(options: { maxBackoffMs?: number } = {}) {
  const bus = new EventBus({ onListenerError: () => {} });
  const socket = new RealSocket({
    url: "ws://test/ws",
    bus,
    WebSocketImpl: FakeWebSocket as unknown as typeof WebSocket,
    random: () => 0.5,
    ...options,
  });
  return { bus, socket };
}

const last = (): FakeWebSocket => FakeWebSocket.instances[FakeWebSocket.instances.length - 1]!;

describe("RealSocket", () => {
  beforeEach(() => {
    FakeWebSocket.instances = [];
    vi.useFakeTimers();
    vi.setSystemTime(1_000_000);
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("becomes connected on open and emits socket.connected", () => {
    const { bus, socket } = setup();
    const connected = vi.fn();
    bus.on("socket.connected", connected);

    socket.connect();
    expect(socket.connectionState).toBe("connecting");
    last().open();

    expect(socket.connectionState).toBe("connected");
    expect(socket.connected).toBe(true);
    expect(connected).toHaveBeenCalledOnce();
  });

  it("delivers envelope payloads to bus listeners", () => {
    const { bus, socket } = setup();
    const online = vi.fn();
    bus.on("device.online", online);
    socket.connect();
    last().open();

    last().message(envelope("device.online", { deviceId: "A", at: 1 }, 1, 1));

    expect(online).toHaveBeenCalledWith({ deviceId: "A", at: 1 });
  });

  it("drops malformed messages without throwing", () => {
    const { bus, socket } = setup();
    const any = vi.fn();
    bus.onAny(any);
    socket.connect();
    last().open();
    any.mockClear();

    expect(() => last().message("not json")).not.toThrow();
    expect(() => last().message({ name: "device.online", payload: {}, at: 1 })).not.toThrow();
    expect(() => last().message({ name: 5, payload: {}, at: 1, seq: 1 })).not.toThrow();
    expect(() => last().message({ name: "device.online", payload: null, at: 1, seq: 1 })).not.toThrow();

    expect(any).not.toHaveBeenCalled();
    expect(socket.metrics.snapshot(Date.now()).droppedFrames).toBe(4);
  });

  it("closes and reconnects on a sequence gap", () => {
    const { socket } = setup();
    socket.connect();
    last().open();
    const first = last();
    first.message(envelope("stream.snapshot", { devices: [], seq: 1 }, 1));
    first.message(envelope("device.online", { deviceId: "A", at: 1 }, 2));
    first.message(envelope("device.online", { deviceId: "A", at: 1 }, 4));

    expect(first.closed).toBe(true);
    expect(socket.connectionState).toBe("disconnected");
    vi.advanceTimersByTime(500);
    expect(FakeWebSocket.instances).toHaveLength(2);
  });

  it("accepts a snapshot at any seq and resumes from it", () => {
    const { bus, socket } = setup();
    const online = vi.fn();
    const snapshot = vi.fn();
    bus.on("device.online", online);
    bus.on("stream.snapshot", snapshot);
    socket.connect();
    last().open();

    last().message(envelope("stream.snapshot", { devices: [], seq: 7 }, 7));
    last().message(envelope("device.online", { deviceId: "A", at: 1 }, 8));

    expect(snapshot).toHaveBeenCalledOnce();
    expect(online).toHaveBeenCalledOnce();
    expect(last().closed).toBe(false);
  });

  it("resyncs when a snapshot is malformed", () => {
    const { socket } = setup();
    socket.connect();
    last().open();
    const first = last();
    first.message(envelope("stream.snapshot", { devices: [{ id: 1 }], seq: 1 }, 1));
    expect(first.closed).toBe(true);
    vi.advanceTimersByTime(500);
    expect(FakeWebSocket.instances).toHaveLength(2);
  });

  it("emits stream.lagged like any other event", () => {
    const { bus, socket } = setup();
    const lagged = vi.fn();
    bus.on("stream.lagged", lagged);
    socket.connect();
    last().open();
    last().message(envelope("stream.snapshot", { devices: [], seq: 1 }, 1));
    last().message(envelope("stream.lagged", { dropped: 4, since: 99 }, 2));
    expect(lagged).toHaveBeenCalledWith({ dropped: 4, since: 99 });
  });

  it("reconnects after a server close using backoff and resets on open", () => {
    const { bus, socket } = setup();
    const disconnected = vi.fn();
    bus.on("socket.disconnected", disconnected);
    socket.connect();
    last().open();

    last().fire("close", {});
    expect(socket.connectionState).toBe("disconnected");
    expect(disconnected).toHaveBeenCalledOnce();

    vi.advanceTimersByTime(499);
    expect(FakeWebSocket.instances).toHaveLength(1);
    vi.advanceTimersByTime(1);
    expect(FakeWebSocket.instances).toHaveLength(2);

    // Fails again before opening: attempt 1 -> 1000ms.
    last().fire("close", {});
    vi.advanceTimersByTime(999);
    expect(FakeWebSocket.instances).toHaveLength(2);
    vi.advanceTimersByTime(1);
    expect(FakeWebSocket.instances).toHaveLength(3);

    // Open resets the attempt counter back to 500ms.
    last().open();
    last().fire("close", {});
    vi.advanceTimersByTime(500);
    expect(FakeWebSocket.instances).toHaveLength(4);
  });

  it("caps backoff at maxBackoffMs", () => {
    const { socket } = setup({ maxBackoffMs: 1000 });
    socket.connect();
    for (let i = 0; i < 5; i += 1) {
      last().fire("close", {});
      vi.advanceTimersByTime(1000);
    }
    expect(FakeWebSocket.instances).toHaveLength(6);
  });

  it("records latency and frames in metrics", () => {
    const { socket } = setup();
    socket.connect();
    last().open();
    last().message(
      envelope(
        "device.telemetry.batch",
        { frames: [{}, {}] , tick: 1, emittedAt: 1 },
        1,
        Date.now() - 30,
      ),
    );
    const snap = socket.metrics.snapshot(Date.now());
    expect(snap.totalTelemetryEvents).toBe(2);
    expect(snap.averageLatencyMs).toBe(30);
    expect(snap.socketConnected).toBe(true);
  });

  it("disconnect() stops reconnecting", () => {
    const { bus, socket } = setup();
    const disconnected = vi.fn();
    bus.on("socket.disconnected", disconnected);
    socket.connect();
    last().open();

    socket.disconnect();
    expect(socket.connectionState).toBe("disconnected");
    vi.runAllTimers();
    expect(FakeWebSocket.instances).toHaveLength(1);
    expect(disconnected).toHaveBeenCalledOnce();
  });

  it("disconnect() cancels a pending reconnect", () => {
    const { socket } = setup();
    socket.connect();
    last().fire("close", {});
    socket.disconnect();
    vi.runAllTimers();
    expect(FakeWebSocket.instances).toHaveLength(1);
  });

  it("notifies state listeners", () => {
    const { socket } = setup();
    const states: string[] = [];
    const off = socket.onStateChange((s) => states.push(s));
    socket.connect();
    last().open();
    off();
    last().fire("close", {});
    expect(states).toEqual(["connecting", "connected"]);
  });
});
