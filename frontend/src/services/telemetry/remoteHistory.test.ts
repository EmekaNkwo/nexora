import { describe, expect, it, vi } from "vitest";

import { fetchHistory, isAbortError } from "@/services/telemetry/remoteHistory";
import { TIME_RANGES } from "@/types/telemetry";

const NOW = 1_800_000_000_000;
const BASE = "http://api.test";
const RANGE = TIME_RANGES["24H"];

const POINT = { timestamp: NOW - 1000, value: 21.5, min: 20, max: 23, count: 12 };

function jsonResponse(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function okEnvelope(data: unknown): unknown {
  return { data, error: null, meta: {} };
}

function stubFetch(response: Response | (() => Promise<Response>)): typeof fetch {
  return vi.fn(async () =>
    typeof response === "function" ? response() : response,
  ) as unknown as typeof fetch;
}

const validData = { deviceId: "a", metric: "temperature", source: "1m", bucketMs: 60_000, points: [POINT] };

describe("fetchHistory", () => {
  it("builds the URL with an encoded id and the range window", async () => {
    const impl = stubFetch(
      jsonResponse(200, okEnvelope({ ...validData, deviceId: "LAG 10/03" })),
    );
    await fetchHistory("LAG 10/03", "temperature", RANGE, NOW, impl, BASE);

    const mock = impl as unknown as ReturnType<typeof vi.fn>;
    const url = new URL(String(mock.mock.calls[0]![0]));
    expect(url.origin).toBe(BASE);
    expect(url.pathname).toBe("/api/v1/devices/LAG%2010%2F03/telemetry");
    expect(url.searchParams.get("metric")).toBe("temperature");
    expect(url.searchParams.get("from")).toBe(String(NOW - RANGE.durationMs));
    expect(url.searchParams.get("to")).toBe(String(NOW));
    expect(url.searchParams.get("buckets")).toBe(String(RANGE.buckets));
  });

  it("tolerates a trailing slash on the base", async () => {
    const impl = stubFetch(jsonResponse(200, okEnvelope(validData)));
    await fetchHistory("a", "temperature", RANGE, NOW, impl, `${BASE}/`);
    const mock = impl as unknown as ReturnType<typeof vi.fn>;
    expect(new URL(String(mock.mock.calls[0]![0])).pathname).toBe("/api/v1/devices/a/telemetry");
  });

  it("maps a 200 response to source and points", async () => {
    const impl = stubFetch(jsonResponse(200, okEnvelope(validData)));
    const result = await fetchHistory("a", "temperature", RANGE, NOW, impl, BASE);
    expect(result).toEqual({ source: "1m", bucketMs: 60_000, points: [POINT] });
  });

  it("accepts an empty points array", async () => {
    const impl = stubFetch(jsonResponse(200, okEnvelope({ ...validData, points: [] })));
    const result = await fetchHistory("a", "temperature", RANGE, NOW, impl, BASE);
    expect(result.points).toEqual([]);
  });

  it("throws the server's error.message on a 400 envelope", async () => {
    const impl = stubFetch(
      jsonResponse(400, {
        data: null,
        error: { code: "invalid_param", message: "buckets must be at most 1000" },
        meta: {},
      }),
    );
    await expect(fetchHistory("a", "temperature", RANGE, NOW, impl, BASE)).rejects.toThrow(
      "buckets must be at most 1000",
    );
  });

  it("throws a status message on a non-2xx without an error envelope", async () => {
    const impl = stubFetch(new Response("<html>bad gateway</html>", { status: 500 }));
    await expect(fetchHistory("a", "temperature", RANGE, NOW, impl, BASE)).rejects.toThrow(
      "History request failed (500)",
    );
  });

  it("throws 'Invalid history response' for a malformed JSON body", async () => {
    const impl = stubFetch(new Response("not json{", { status: 200 }));
    await expect(fetchHistory("a", "temperature", RANGE, NOW, impl, BASE)).rejects.toThrow(
      "Invalid history response",
    );
  });

  it("throws 'Invalid history response' when a point field is not a finite number", async () => {
    const bad = { ...validData, points: [{ ...POINT, max: "9" }] };
    const impl = stubFetch(jsonResponse(200, okEnvelope(bad)));
    await expect(fetchHistory("a", "temperature", RANGE, NOW, impl, BASE)).rejects.toThrow(
      "Invalid history response",
    );
  });

  it("throws 'Invalid history response' for an unknown source", async () => {
    const impl = stubFetch(jsonResponse(200, okEnvelope({ ...validData, source: "5m" })));
    await expect(fetchHistory("a", "temperature", RANGE, NOW, impl, BASE)).rejects.toThrow(
      "Invalid history response",
    );
  });

  it("throws 'Invalid history response' when the echoed deviceId does not match", async () => {
    const impl = stubFetch(jsonResponse(200, okEnvelope({ ...validData, deviceId: "other" })));
    await expect(fetchHistory("a", "temperature", RANGE, NOW, impl, BASE)).rejects.toThrow(
      "Invalid history response",
    );
  });

  it("throws 'Invalid history response' when the echoed metric does not match", async () => {
    const impl = stubFetch(jsonResponse(200, okEnvelope({ ...validData, metric: "humidity" })));
    await expect(fetchHistory("a", "temperature", RANGE, NOW, impl, BASE)).rejects.toThrow(
      "Invalid history response",
    );
  });

  it.each([0, -5, 1.5, "60000", null, Number.POSITIVE_INFINITY])(
    "throws 'Invalid history response' for bucketMs %s",
    async (bad) => {
      const impl = stubFetch(jsonResponse(200, okEnvelope({ ...validData, bucketMs: bad })));
      await expect(fetchHistory("a", "temperature", RANGE, NOW, impl, BASE)).rejects.toThrow(
        "Invalid history response",
      );
    },
  );

  it("throws 'Invalid history response' when bucketMs is missing", async () => {
    const withoutWidth: Record<string, unknown> = { ...validData };
    delete withoutWidth.bucketMs;
    const impl = stubFetch(jsonResponse(200, okEnvelope(withoutWidth)));
    await expect(fetchHistory("a", "temperature", RANGE, NOW, impl, BASE)).rejects.toThrow(
      "Invalid history response",
    );
  });

  it("throws 'Invalid history response' when the envelope shape is wrong", async () => {
    const impl = stubFetch(jsonResponse(200, { points: [] }));
    await expect(fetchHistory("a", "temperature", RANGE, NOW, impl, BASE)).rejects.toThrow(
      "Invalid history response",
    );
  });

  it("throws a clear error before fetching when no base is configured", async () => {
    const impl = stubFetch(jsonResponse(200, okEnvelope(validData)));
    await expect(fetchHistory("a", "temperature", RANGE, NOW, impl)).rejects.toThrow(
      /backend/i,
    );
    expect(impl).not.toHaveBeenCalled();
  });

  it("passes the abort signal to fetch", async () => {
    const impl = stubFetch(jsonResponse(200, okEnvelope(validData)));
    const controller = new AbortController();
    await fetchHistory("a", "temperature", RANGE, NOW, impl, BASE, controller.signal);
    const mock = impl as unknown as ReturnType<typeof vi.fn>;
    expect((mock.mock.calls[0]![1] as RequestInit).signal).toBe(controller.signal);
  });

  it("rethrows an AbortError unchanged so callers can ignore it", async () => {
    const abort = new DOMException("aborted", "AbortError");
    const impl = vi.fn(async () => {
      throw abort;
    }) as unknown as typeof fetch;
    await expect(fetchHistory("a", "temperature", RANGE, NOW, impl, BASE)).rejects.toBe(abort);
  });

  it("wraps a network failure in a user-friendly error", async () => {
    const impl = vi.fn(async () => {
      throw new TypeError("Failed to fetch");
    }) as unknown as typeof fetch;
    await expect(fetchHistory("a", "temperature", RANGE, NOW, impl, BASE)).rejects.toThrow(
      "Could not reach the Nexora backend",
    );
  });
});

describe("isAbortError", () => {
  it("recognises only AbortError DOMExceptions", () => {
    expect(isAbortError(new DOMException("x", "AbortError"))).toBe(true);
    expect(isAbortError(new DOMException("x", "NetworkError"))).toBe(false);
    expect(isAbortError(new Error("AbortError"))).toBe(false);
  });
});
