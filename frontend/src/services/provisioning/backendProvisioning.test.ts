import { describe, expect, it, vi } from "vitest";

import { powerOnDevice, registerDevice } from "@/services/provisioning/backendProvisioning";
import type { ProvisionRequest } from "@/types/device";

const REQUEST: ProvisionRequest = {
  id: "LAG-3092",
  name: "Cold Chain 3092",
  type: "temperature-sensor",
  model: "NX-T100",
  groupId: "grp-cold-storage",
  firmwareVersion: "v2.4.0",
  siteId: "site-lagos",
  location: { lat: 6.5, lng: 3.3, site: "Lagos Hub", city: "Lagos", region: "West Africa" },
};

function reply(status: number, body: unknown, asText = false): typeof fetch {
  return vi.fn(async () =>
    new Response(asText ? String(body) : JSON.stringify(body), { status }),
  ) as unknown as typeof fetch;
}

describe("registerDevice", () => {
  it("POSTs the registration body to the backend and reports ok on 201", async () => {
    const fetchImpl = reply(201, { data: { id: "LAG-3092" }, error: null });
    const result = await registerDevice(REQUEST, fetchImpl, "http://be.test/");

    expect(result).toEqual({ kind: "ok" });
    const [url, init] = vi.mocked(fetchImpl).mock.calls[0]!;
    expect(url).toBe("http://be.test/api/v1/devices");
    expect(init?.method).toBe("POST");
    expect(new Headers(init?.headers).get("Content-Type")).toBe("application/json");
    expect(JSON.parse(String(init?.body))).toEqual({
      id: "LAG-3092",
      name: "Cold Chain 3092",
      type: "temperature-sensor",
      model: "NX-T100",
      firmwareVersion: "v2.4.0",
      location: { lat: 6.5, lng: 3.3, site: "Lagos Hub", city: "Lagos", region: "West Africa" },
    });
  });

  it("maps 409 to exists", async () => {
    const fetchImpl = reply(409, {
      data: null,
      error: { code: "device_exists", message: "Device LAG-3092 already exists" },
    });
    expect(await registerDevice(REQUEST, fetchImpl, "http://be.test")).toEqual({
      kind: "exists",
    });
  });

  it("maps 400 to invalid with the form field and server message", async () => {
    const fetchImpl = reply(400, {
      data: null,
      error: { code: "invalid_request", message: "name: must not be empty", field: "name" },
    });
    expect(await registerDevice(REQUEST, fetchImpl, "http://be.test")).toEqual({
      kind: "invalid",
      field: "name",
      message: "must not be empty",
    });
  });

  it("maps nested location fields onto the location form field", async () => {
    const fetchImpl = reply(400, {
      error: { code: "invalid_request", message: "lat out of range", field: "location.lat" },
    });
    const result = await registerDevice(REQUEST, fetchImpl, "http://be.test");
    expect(result).toMatchObject({ kind: "invalid", field: "location" });
  });

  it("falls back to the form-level field for an unknown or missing field", async () => {
    const fetchImpl = reply(400, { error: { code: "invalid_request", message: "bad body" } });
    expect(await registerDevice(REQUEST, fetchImpl, "http://be.test")).toEqual({
      kind: "invalid",
      field: "form",
      message: "bad body",
    });
  });

  it("throws a friendly error for other statuses", async () => {
    await expect(
      registerDevice(REQUEST, reply(500, "boom", true), "http://be.test"),
    ).rejects.toThrow("Registration failed (500)");
    await expect(
      registerDevice(
        REQUEST,
        reply(503, { error: { code: "unavailable", message: "database down" } }),
        "http://be.test",
      ),
    ).rejects.toThrow("database down");
  });

  it("throws a friendly error when the backend is unreachable or unset", async () => {
    const down = vi.fn(async () => {
      throw new TypeError("network");
    }) as unknown as typeof fetch;
    await expect(registerDevice(REQUEST, down, "http://be.test")).rejects.toThrow(
      "Could not reach the Nexora backend",
    );
    await expect(registerDevice(REQUEST, vi.fn() as unknown as typeof fetch, undefined)).rejects.toThrow(
      "NEXT_PUBLIC_NEXORA_BACKEND",
    );
  });
});

describe("powerOnDevice", () => {
  it("POSTs the power-on body (with siteId) to the emulator", async () => {
    const fetchImpl = reply(201, { id: "LAG-3092" });
    await powerOnDevice(REQUEST, fetchImpl, "http://em.test/");

    const [url, init] = vi.mocked(fetchImpl).mock.calls[0]!;
    expect(url).toBe("http://em.test/devices");
    expect(init?.method).toBe("POST");
    expect(new Headers(init?.headers).get("Content-Type")).toBe("application/json");
    expect(JSON.parse(String(init?.body))).toEqual({
      id: "LAG-3092",
      type: "temperature-sensor",
      model: "NX-T100",
      firmwareVersion: "v2.4.0",
      siteId: "site-lagos",
    });
  });

  it("treats 409 (already running) as success so a retry can proceed", async () => {
    await expect(
      powerOnDevice(REQUEST, reply(409, "device running", true), "http://em.test"),
    ).resolves.toBeUndefined();
  });

  it("throws the emulator's message on 400", async () => {
    await expect(
      powerOnDevice(REQUEST, reply(400, "unknown site", true), "http://em.test"),
    ).rejects.toThrow("unknown site");
  });

  it("throws on a missing siteId without calling fetch", async () => {
    const fetchImpl = reply(201, {});
    await expect(powerOnDevice({ ...REQUEST, siteId: undefined }, fetchImpl, "http://em.test")).rejects.toThrow("site");
    expect(fetchImpl).not.toHaveBeenCalled();
  });

  it("throws friendly errors when unreachable or unconfigured", async () => {
    const down = vi.fn(async () => {
      throw new TypeError("network");
    }) as unknown as typeof fetch;
    await expect(powerOnDevice(REQUEST, down, "http://em.test")).rejects.toThrow(
      "Could not reach the emulator",
    );
    await expect(powerOnDevice(REQUEST, reply(201, {}), undefined)).rejects.toThrow(
      "NEXT_PUBLIC_NEXORA_EMULATOR",
    );
  });
});
