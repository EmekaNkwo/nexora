import { afterEach, describe, expect, it, vi } from "vitest";

import { toWebSocketUrl } from "@/services/websocket/transport";

describe("toWebSocketUrl", () => {
  it("converts http to ws and appends /ws", () => {
    expect(toWebSocketUrl("http://localhost:8080")).toBe("ws://localhost:8080/ws");
  });
  it("converts https to wss", () => {
    expect(toWebSocketUrl("https://api.example.com")).toBe("wss://api.example.com/ws");
  });
  it("ignores trailing slashes", () => {
    expect(toWebSocketUrl("http://h:1/")).toBe("ws://h:1/ws");
  });
  it("passes ws and wss through", () => {
    expect(toWebSocketUrl("ws://h")).toBe("ws://h/ws");
    expect(toWebSocketUrl("wss://h")).toBe("wss://h/ws");
  });
});

describe("isBackendMode", () => {
  afterEach(() => {
    vi.unstubAllEnvs();
    vi.resetModules();
  });

  it("is false when the env var is unset or blank", async () => {
    vi.stubEnv("NEXT_PUBLIC_NEXORA_BACKEND", "");
    vi.resetModules();
    const mod = await import("@/services/websocket/transport");
    expect(mod.isBackendMode()).toBe(false);
    expect(mod.backendUrl).toBeUndefined();
  });

  it("is true and trimmed when set", async () => {
    vi.stubEnv("NEXT_PUBLIC_NEXORA_BACKEND", "  http://x:1  ");
    vi.resetModules();
    const mod = await import("@/services/websocket/transport");
    expect(mod.isBackendMode()).toBe(true);
    expect(mod.backendUrl).toBe("http://x:1");
  });
});
