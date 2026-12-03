import { describe, expect, it, vi } from "vitest";

import { outage, setFault, spike } from "@/services/simulator/emulatorControl";

const BASE = "http://emu.test:8090";

function stubFetch(
  response: Response | Error,
): ReturnType<typeof vi.fn> & typeof fetch {
  return vi.fn(async () => {
    if (response instanceof Error) throw response;
    return response;
  }) as unknown as ReturnType<typeof vi.fn> & typeof fetch;
}

function noContent(): Response {
  return new Response(null, { status: 204 });
}

function lastCall(fetchImpl: ReturnType<typeof vi.fn>): {
  url: string;
  init: RequestInit;
} {
  const [url, init] = fetchImpl.mock.calls[0] as [string, RequestInit];
  return { url, init };
}

describe("emulatorControl requests", () => {
  it("setFault POSTs {active} as JSON to /faults/{id}", async () => {
    const f = stubFetch(noContent());
    await setFault("LAG-1003", true, f, BASE);
    const { url, init } = lastCall(f);
    expect(url).toBe(`${BASE}/faults/LAG-1003`);
    expect(init.method).toBe("POST");
    expect(new Headers(init.headers).get("Content-Type")).toBe(
      "application/json",
    );
    expect(init.body).toBe(JSON.stringify({ active: true }));
  });

  it("spike POSTs an empty JSON object and URL-encodes the id", async () => {
    const f = stubFetch(noContent());
    await spike("a b/c", f, `${BASE}/`);
    const { url, init } = lastCall(f);
    expect(url).toBe(`${BASE}/faults/a%20b%2Fc/spike`);
    expect(init.method).toBe("POST");
    expect(new Headers(init.headers).get("Content-Type")).toBe(
      "application/json",
    );
    expect(init.body).toBe("{}");
  });

  it("outage POSTs {seconds} to /outage", async () => {
    const f = stubFetch(noContent());
    await outage(45, f, BASE);
    const { url, init } = lastCall(f);
    expect(url).toBe(`${BASE}/outage`);
    expect(init.body).toBe(JSON.stringify({ seconds: 45 }));
  });
});

describe("emulatorControl errors", () => {
  it("throws the trimmed response text on non-2xx", async () => {
    const f = stubFetch(
      new Response("  seconds must be 1-600\n", { status: 400 }),
    );
    await expect(outage(0, f, BASE)).rejects.toThrow("seconds must be 1-600");
  });

  it("bounds the length of the error text", async () => {
    const f = stubFetch(new Response("x".repeat(5000), { status: 500 }));
    const error = await spike("a", f, BASE).catch((e: unknown) => e);
    expect(error).toBeInstanceOf(Error);
    expect((error as Error).message.length).toBeLessThanOrEqual(200);
  });

  it("falls back to a status message when the body is empty", async () => {
    const f = stubFetch(new Response("", { status: 415 }));
    await expect(spike("a", f, BASE)).rejects.toThrow(
      "Emulator request failed (415)",
    );
  });

  it("maps network failures to a friendly error", async () => {
    const f = stubFetch(new TypeError("Failed to fetch"));
    await expect(setFault("a", false, f, BASE)).rejects.toThrow(
      /Could not reach the emulator/,
    );
  });

  it("throws when no emulator is configured", async () => {
    const f = stubFetch(noContent());
    await expect(spike("a", f, undefined)).rejects.toThrow(
      /NEXT_PUBLIC_NEXORA_EMULATOR/,
    );
    expect(f).not.toHaveBeenCalled();
  });
});
