# Backend provisioning — design

Status: approved 2026-12-03. Builds on Phase 1 (`2026-12-02-phase1-foundation-design.md`).

## Goal

In backend mode, "Add device" really creates a device: the backend registers and stores it, the emulator powers it on as emulated hardware, and the dialog advances on real events until the device is online. Simulator mode keeps its in-browser flow.

## Decisions

- **Register, then power on.** The frontend calls the backend to register, then the emulator to power on. The backend never calls the emulator.
- **Emulator restores provisioned devices** on startup from the backend, which is the single source of truth.
- **Groups are not stored** by the backend yet, so the dialog hides the Group field in backend mode.
- **Out of scope:** delete/decommission, groups, auth.

## 1. Backend

### Storage
Migration `00004_device_origin.sql`: `ALTER TABLE devices ADD COLUMN origin text NOT NULL DEFAULT 'self' CHECK (origin IN ('self','api'))`. `store.Device` gains `Origin`. A new `DeviceRepo.Insert(ctx, d)` does a plain `INSERT` and returns `store.ErrDeviceExists` on unique violation (pgconn code 23505). `Upsert` never changes `origin` or `name` on conflict (a hello must not rename an API-registered device; see Registry). `List`/load returns origin.

### Registry
- `device.View` gains `Origin string` (JSON `origin`). `Load` carries it.
- New `Registry.Register(ctx, reg Registration) (View, error)`:
  - It returns `device.ErrExists` if the ID is in memory.
  - Otherwise it calls `Insert` *synchronously* with the caller's ctx, so a 201 means the device is stored. A unique violation maps to `ErrExists`.
  - On success it adds the View to the registry: status `offline`, origin `api`, the given name, an empty Latest.
  - It then emits `device.provisioned` with the View.
- `Hello` for a known device keeps `v.Name` (no more "site + id" overwrite for known devices); everything else is unchanged. A new device from hello gets origin `self`.

### HTTP
- **`POST /api/v1/devices`**
  - **Body:** `{id, name, type, model, firmwareVersion, location:{lat,lng,site,city,region}}`.
  - **Body rules:**
    - The body must be at most 16 KiB.
    - `Content-Type: application/json` is required (415 otherwise).
    - Unknown fields are rejected (400).
  - **Validation:**
    - `id`: `protocol.ValidDeviceID`.
    - `name`: 1–128 characters after trimming.
    - `type`: a known `protocol` device type.
    - `model`, `firmwareVersion`, `site`, `city`, `region`: non-empty, within the `protocol` caps (`MaxIdentLen`/`MaxNameLen`).
    - `lat` must be in [-90, 90] and `lng` in [-180, 180].
  - **Errors:**
    - 400 `invalid_request`: the message names the first bad field. `error.field` is also set to the JSON field name so the UI can attach it.
    - 409 `device_exists`: "Device <id> already exists".
  - **Success:** 201 with the REST envelope and the device in the same JSON shape as `GET /devices/{id}`.
- **`GET /api/v1/devices`:** gains an optional `origin` filter (`self`|`api`; any other value → 400).
- **CORS:** `/api/*` allows methods `GET, POST, OPTIONS`; origins are still exact-match.
- **Router:** the `Devices` interface gains `Register`.

## 2. Emulator

### Power on
- **`POST /devices`**
  - **Body:** `{id, type, model, firmwareVersion, siteId}`. It goes through the existing `withCORS(requireJSON(...))` chain.
  - **Validation:** `id` must pass `protocol.ValidDeviceID`; type, model (for that type) and site must be known.
  - **Success:** 201 `{"id":...}`.
  - **Errors:** 409 if a device with that ID is already running (fleet or provisioned); 400 for an unknown type, model or site.
- **Device construction:**
  - `emulator.NewProvisionedDevice(seed, id, type, model, firmware, site)` builds a device at the site centre.
  - Its RNG comes from `DeriveSeed(seed, "provisioned:"+id)` and it is not faulty.
  - It uses the type's normal metric profile (`buildMetricEntries`) and is settled like the fleet.
- **Running it:**
  - A small `emulator.Runner` owns the set of running device IDs (mutex) and starts `RunDevice` goroutines on the shared ctx and WaitGroup.
  - Both `startFleet` and `POST /devices` go through it, so duplicates are detected.
  - Faults work for the new device because it uses the shared `Faults`.

### Restore
- **Flag:** `--backend` (default empty = no restore). Compose passes `http://nexora:8080`.
- **Restore procedure:**
  - After the fleet starts, a goroutine pages `GET {backend}/api/v1/devices?origin=api&limit=200` following `meta.nextCursor`.
  - It maps each `location.site` (a site *name*) to a `Site`.
  - It powers each device on via the Runner. Already-running devices and unknown sites are skipped with a Warn.
  - On a network or 5xx error it retries with backoff from 1 s to 30 s until ctx ends.
  - Responses are size-limited and validated.

## 3. Frontend (backend mode)

- **`services/provisioning/backendProvisioning.ts`** (pure, injectable `fetchImpl`/`base`):
  - `registerDevice(req)` → POST backend. It maps 409 → `{kind:"exists"}`, 400 → `{kind:"invalid", field, message}`, and anything else → an error with a friendly message.
  - `powerOnDevice(req, siteId)` → POST emulator.
- **Stage machine** (pure reducer `provisionStageFor(event, id)` plus a driver):
  - **Registering:** the backend POST.
  - **Authenticating:** the emulator POST.
  - **Configuring:** wait for `device.patch` whose patches include the ID, or `device.online` for the ID.
  - **Connecting:** wait for `device.online` for the ID.
  - **Online:** the toast appears and the dialog closes.
  - **Waiting and failure:** the waits listen on the event bus with a 20 s timeout per wait; a timeout fails with a clear message. The job is stored through the existing `upsertProvisionJob`, so the dialog's progress list keeps working.
- **Retry:** if registration succeeded and power-on failed, "Try again" skips registration.
- **Form errors:** a 409 or 400 on registration returns to the form with the error on the matching field (`id` for 409).
- **`platform.provisionDevice`** branches on `isBackendMode()`. Simulator mode is unchanged. The dialog hides Group in backend mode.
- **Toast:** the existing toast and close-on-success apply to both modes.

## 4. Testing (TDD)

- **Go:**
  - `store`: migration default, `Insert` conflict, origin round-trip, and `Upsert` not touching name/origin.
  - `device`: `Register` cases, and `Hello` keeping the name.
  - `httpapi`: validation table, 409, 201 + event, 415, origin filter, CORS POST.
  - `emulator`: handler cases, Runner duplicate detection, `NewProvisionedDevice` determinism, restore paging/retry against an `httptest` server.
  - Integration (`test/integration`): POST a device, then start it via `emulator.Runner` (or the handler), then expect `device.provisioned` and `device.online` over the WS, plus `origin=api` listing.
- **Vitest:** the clients (URL, method, body, error mapping), the stage reducer, the driver with a fake bus (success, timeout, retry skips register), and the platform branch.
- **Playwright:** in backend mode, provision through the dialog and expect the toast and the device row.
