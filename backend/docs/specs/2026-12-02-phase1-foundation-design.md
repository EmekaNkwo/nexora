# Nexora Backend — Phase 1: Foundation

**Date:** 2026-12-02
**Status:** Approved design, pending implementation plan
**Scope:** Phase 1 of 4

## Context

Nexora is currently frontend-only: the device simulator, `MockSocket` transport, ingestion,
alert engine, rule engine, commands and firmware rollouts all run in the browser, connected by
one typed event bus (`frontend/src/types/events.ts`). This project turns it into a real IoT
platform with a Go backend, delivered in four phases, each with its own spec → plan → build cycle:

1. **Foundation (this spec)** — Go service, device registry, telemetry ingestion and storage,
   REST reads, WebSocket stream replacing `MockSocket`, Go device emulator over MQTT.
2. **Detection** — thresholds (hysteresis, scope), alert engine, rule engine server-side.
3. **Actuation** — command lifecycle downlinked over MQTT; closes the telemetry → alert → rule →
   command → physics loop.
4. **Fleet ops** — firmware rollouts, provisioning, authentication.

## Goals

- Devices are external processes that speak MQTT to the platform, as real hardware would.
- Telemetry is stored durably; chart history beyond the live window is real data, not regenerated.
- The frontend's stores, hooks and components are unchanged; only the transport is swapped.
- The zero-infrastructure browser demo keeps working when no backend is configured.

## Non-goals (Phase 1)

Alerts, thresholds, rules, commands, firmware, provisioning UI, authentication, multi-tenancy.
Phase 1 binds to localhost only; auth arrives in Phase 4.

## Architecture

Modular monolith with two binaries in one Go module at `backend/`.

```
cmd/emulator ──MQTT──► Mosquitto ◄──MQTT── cmd/nexora
 (N virtual devices,     (broker)          ├─ ingest    subscribe telemetry/status/hello, validate, batch → COPY
  OU-process signals,                      ├─ device    registry, status derivation, last-seen
  seeded, LWT per device)                  ├─ bus       in-process typed event bus (generics)
                                           ├─ stream    WebSocket hub, envelopes coalesced per 250 ms
                                           └─ httpapi   REST /api/v1, healthz/readyz, /metrics
                                                 │
                                       Postgres + TimescaleDB
```

### Layout

```
backend/
  cmd/nexora/          server entrypoint; composition root (wiring only)
  cmd/emulator/        device fleet emulator
  internal/config/     env loading + validation
  internal/bus/        typed in-process event bus
  internal/device/     registry, status derivation
  internal/telemetry/  validation, batcher, history queries, bucket selection
  internal/ingest/     MQTT subscriber → telemetry/device
  internal/stream/     WebSocket hub, snapshot, per-client backpressure
  internal/httpapi/    handlers, response envelope, middleware
  internal/store/      pgx repositories, embedded goose migrations
  internal/emulator/   signals (OU process), profiles, fleet, faults
  pkg/protocol/        MQTT topic names + payload structs shared by server and emulator
```

### Libraries

Go 1.27 (matches the local toolchain), stdlib `net/http` routing, `jackc/pgx/v5` (hand-written queries behind repository interfaces; sqlc dropped — its parser needs cgo and Phase 1 has ~6 queries), `pressly/goose/v3` (embedded migrations),
`eclipse/paho.golang` (MQTT v5 with autopaho), `coder/websocket`, `log/slog`,
`prometheus/client_golang`, `testcontainers-go`.

## MQTT protocol

| Topic                                  | Dir             | QoS          | Payload |
| -------------------------------------- | --------------- | ------------ | ------- |
| `nexora/v1/devices/{id}/hello`         | device → server | 1            | `{type, model, fw, location:{lat,lng,site,city,region}}` — self-registration on connect |
| `nexora/v1/devices/{id}/telemetry`     | device → server | 0            | `{seq, ts, values:{<MetricKey>: number}}` — sparse |
| `nexora/v1/devices/{id}/status`        | device → server | 1, retained  | `{state:"online"\|"offline", reason?, fw, ts}`; LWT publishes `offline`/`signal-loss` |

- Payloads are JSON; structs live in `pkg/protocol`. `ts` is Unix milliseconds.
- One MQTT connection per device (client id = device id) so LWT is genuine.
- Phase 3 adds `…/commands` and `…/commands/ack` on the same pattern.

### Validation (on ingest)

A frame is dropped and counted (`nexora_ingest_dropped_total{reason}`) when: the topic device id
is malformed; JSON fails to decode; a metric key is not a known `MetricKey`; a value is NaN/Inf
or outside the metric's hard bounds; `ts` is more than 5 minutes ahead of or 24 hours behind the
server clock; `seq` is not greater than the last seen (duplicate/out-of-order). Telemetry from an
unregistered device is dropped with reason `unknown_device` until its `hello` arrives.

## Data model

```sql
devices (
  id text primary key, name text not null, type text not null, model text not null,
  firmware text not null, site text, city text, region text,
  lat double precision, lng double precision,
  status text not null, last_seen_at timestamptz, created_at timestamptz not null default now()
)

telemetry (
  device_id text not null, ts timestamptz not null, metric smallint not null, value real not null,
  primary key (device_id, metric, ts)
)  -- hypertable on ts, 1-day chunks, compress after 2 days, retain 30 days

telemetry_1m, telemetry_1h  -- continuous aggregates: avg, min, max, count, last(value, ts)
```

Long format keeps sparse metrics free of null columns. `metric` is a small integer mapped in
`pkg/protocol` to the `MetricKey` strings.

## Data flow

1. **Ingest:** the MQTT handler validates the frame, then (a) pushes rows onto a bounded channel
   and (b) updates the in-memory registry. Handlers never block on the database.
2. **Batcher:** flushes every 500 ms or 5,000 rows via `pgx.CopyFrom`. If the channel is full,
   the newest frames are dropped and counted; memory is bounded. On DB error it retries with
   exponential backoff while the buffer absorbs short outages.
3. **Registry:** derives condition status (`online`/`offline`) from LWT/status messages and a
   reporting-gap sweep (backstop: no telemetry for 3× the device's report interval → offline).
   Lifecycle statuses (`maintenance`/`updating`) are reserved for later phases. Status changes are
   persisted asynchronously and published on the bus.
4. **Bus → stream:** the hub subscribes to the bus and coalesces envelopes every 250 ms, emitting
   `device.telemetry.batch`, `device.patch`, `device.online`, `device.offline`,
   `device.status.changed`, `device.provisioned` (on first `hello`).

## WebSocket stream (`/ws`)

- Wire format is the existing `NexoraEnvelope`: `{name, payload, at, seq}`; `seq` is monotonic
  per server process.
- On connect the server sends a `stream.snapshot` envelope (all devices + latest values), then
  live envelopes. A client that detects a `seq` gap reconnects for a fresh snapshot.
- Each client has a bounded send queue. When it fills, frames are dropped and a `stream.lagged`
  envelope is sent; a client lagged for more than 10 s is closed with status 1008.
- Origin is checked against `NEXORA_ALLOWED_ORIGINS`.

## REST API (`/api/v1`)

Response envelope: `{"data": …, "error": null | {"code","message"}, "meta": {…}}`.

- `GET /devices?status=&type=&region=&q=&sort=&cursor=&limit=` — cursor pagination, `limit` ≤ 200.
- `GET /devices/{id}` — 404 envelope when absent.
- `GET /devices/{id}/telemetry?metric=&from=&to=&buckets=` — returns
  `AggregatedPoint[]` (`timestamp, value, min, max, count`). Source chosen by range:
  ≤ 2 h raw, ≤ 3 d `telemetry_1m`, else `telemetry_1h`; then re-bucketed to `buckets`
  (default 144, max 1,000).
- `GET /healthz` (process alive), `GET /readyz` (DB + MQTT connected), `GET /metrics`
  (ingest rate, drops by reason, batch latency, queue depth, WS clients).

All query parameters are validated; invalid input returns 400 with a specific message.

## Emulator (`cmd/emulator`)

- Ports `frontend/src/services/simulator/signals.ts` (Ornstein–Uhlenbeck, `√dt` noise scaling,
  decaying spikes, progressive faults) and `profiles.ts` / `locations.ts`, with mulberry32
  seeding so the same seed yields the same fleet as the browser.
- Flags: `--devices` (default 500), `--seed`, `--interval`, `--broker`, `--connect-rate`.
- One MQTT client per device; publishes `hello`, retained `online` status, then telemetry.
  Connects are staggered by `--connect-rate`; it raises `RLIMIT_NOFILE` at startup for large fleets.
- Fault injection via a small HTTP control API (`POST /faults/{deviceId}`, `POST /outage`) so
  the simulator panel (`⌘⇧S`) keeps working in backend mode. An outage drops connections
  without a clean disconnect so LWT fires.

## Frontend integration

- New `frontend/src/services/websocket/realSocket.ts` implementing the `MockSocket` surface
  (`connect`, `disconnect`, `onStateChange`, `connectionState`, `connected`, `metrics`); it emits
  received envelopes onto the existing `EventBus`.
- `platform.ts` chooses the transport by `NEXT_PUBLIC_NEXORA_BACKEND`. Unset = today's behaviour,
  including the in-browser simulator.
- `stream.snapshot` and `stream.lagged` are added to `NexoraEventMap` in `types/events.ts`;
  they are the only additions to the event vocabulary in Phase 1.
- Reconnect with exponential backoff + jitter; a fresh snapshot is applied on every connect.
- In backend mode, device history charts fetch from the REST telemetry endpoint and the
  "regenerated history" marker is hidden.
- Browser alert and rule engines keep running on bus events until Phase 2.

## Error handling

- Config from environment, validated at startup; missing/invalid values fail fast with a message
  naming the variable (`DATABASE_URL`, `MQTT_URL`, `HTTP_ADDR`, `NEXORA_ALLOWED_ORIGINS`).
- Errors wrapped with `%w`; logged once at the boundary with structured fields
  (`device_id`, `topic`, `component`). API errors never leak internals.
- MQTT: autopaho reconnects and resubscribes. DB down: `/readyz` fails, batcher retries.
- MQTT handlers and HTTP handlers recover from panics and count them.
- Graceful shutdown on SIGINT/SIGTERM: stop HTTP accept → stop MQTT subscription → flush
  batcher → close WS clients with 1001, all bounded by a 15 s deadline.

## Testing

TDD throughout; 80%+ coverage on `internal/` and `pkg/`.

- **Unit (table-driven, `-race`):** payload validation, metric mapping, status derivation and
  gap sweep, bucket source selection, batcher flush triggers and drop behaviour, hub coalescing
  and slow-client handling, emulator signal properties ported from `signals.test.ts`
  (e.g. cold-storage holds ±1 °C over 500 ticks; same seed → identical series).
- **Integration (`testcontainers-go`: TimescaleDB + Mosquitto):** N emulated devices → rows in
  the hypertable and envelopes on a WS test client; killing a device connection yields
  `device.offline` via LWT; telemetry endpoint returns min/max envelopes over aggregated data.
- **Frontend:** Vitest for `RealSocket` (envelopes reach the bus; reconnect applies snapshot);
  existing 244 tests unchanged.
- **E2E:** one Playwright check that the dashboard populates from the real backend stack.
- **CI:** new `backend` job — `go vet`, `golangci-lint`, `go test -race -cover ./...`.

## Ops

- Root `docker-compose.yml`: `timescaledb`, `mosquitto` (anonymous, bound to localhost for
  Phase 1), `nexora`, `emulator`.
- `backend/Makefile`: `dev`, `test`, `lint`, `migrate`.
- Multi-stage Dockerfiles producing distroless images.

## Risks

- **5k MQTT connections on a laptop** — mitigated by staggered connects, raised fd limits and
  a 500-device default.
- **Ingest outpacing COPY** — bounded queue with counted drops, visible in `/metrics`.
- **Emulator/browser simulator drift** — signal property tests are ported from the TS suite so
  both implementations are held to the same assertions.
