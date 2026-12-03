# Phase 2 backlog

Follow-ups that came out of the Phase 1 per-task reviews and the final whole-branch review. Nothing here blocks Phase 1; each item has a short reason and a pointer to the code.

## Larger items

1. **Event and persistence ordering.** `Registry.finish`/`emit` run outside `r.mu` from two goroutines (sweeper and MQTT handler), so an offline→online pair can be published, or persisted, in the wrong order. It heals on the next transition or snapshot resync. Fix: take an `emitMu` before releasing `r.mu`, and use a per-device serialised writer. (`internal/device/registry.go`)
2. **Retention and compression for the continuous aggregates.** `telemetry_1m` and `telemetry_1h` have no retention or compression policy. At 500 devices `telemetry_1m` grows by about 3M rows a day. (`internal/store/migrations/00003_aggregates.sql`)
3. **Bounded persistence writer and explicit pool sizing.** Registry persistence starts one goroutine per change (5 s timeout each) on the shared default pgx pool. A reconnect storm, or a retained-hello replay (about 1,500 writes), competes with the batcher's `CopyFrom`. (`internal/device/registry.go`, `internal/app/app.go`)
4. **Shared Go↔TS wire fixture.** Go tests should emit golden envelope JSON that a Vitest test parses through `parseEvent`. The frontend guards reject a whole snapshot if one device fails validation, so drift on either side (a new metric or device type) would cause a resync loop.

## Ingest and protocol

- Retained-hello replay on every resubscribe causes about 500 upserts and patch events, and resets `Seq`. Skip the reset and the upsert when the MQTT retain flag is set or nothing has changed.
- Emulator: post-outage reconnects ignore `--connect-rate`, and the fault endpoints accept ids that aren't in the fleet (they should return 404).
- Missing tests: boundary and `+Inf` validation cases, and the invalid-hello drop counter.
- Drop the now-unused `ts` parameter of `Registry.Observe` (this needs an `ingest.Registry` interface change).

## Server lifecycle and HTTP

- Tests for the skipped-wait shutdown branches (MQTT disconnect timeout, sweeper timeout) and for the skipped `hub.Wait` branch.
- The `app_test` silent-connection test has a tight 3 s bound and a 200 ms sleep, and waits an extra 15 s on pass.
- Hub tests rely on wall-clock sleeps. An injectable clock would remove flake risk under CI `-race`.
- `/metrics`: add batch latency and an HTTP panic counter (both named in the spec).
- `GET /devices`: validate the `status`, `type` and `region` filter values (currently an unknown value returns an empty list).
- Use `goose` session locking before running more than one replica.

## Frontend (backend mode)

- 30D history: the server's first bucket can start before `now − duration`. Use `time_bucket(..., origin => from)` and keep it in step with the seam logic.
- Small history artefacts: the 6H motion seam step (180 s server buckets vs 150 s local), `delta` using bucket values, and the sum line sitting above the per-sample envelope.
- Simulator panel: add a UI to clear emulator faults. Reopening the panel during a pending request re-enables the buttons.
- Hide the TopBar Start/Pause button in backend mode (it is a no-op).

## Security and operations (Phase 4 with auth)

- DNS rebinding: coder/websocket always accepts Origin == Host, and the REST API has no Host allow-list.
- Credentials in `MQTT_URL` are ignored (autopaho needs `ConnectUsername`/`ConnectPassword`), and the emulator logs the raw `--broker` URL.
- Pin base images and GitHub Actions by digest or SHA.
- Store tests: weighted 1m/1h aggregate checks, policy checks, and a container per package to reduce CI time.

## Provisioning follow-ups

- If a device's own hello arrives while its registration is being saved (a rare race), the UI shows the automatic "<site> <id>" name until a reload, because `device.patch` carries no name or origin. Add both to the patch event.
- A lost response to a successful `POST /api/v1/devices` leaves the operator with "already registered" on retry; a delete/decommission endpoint would give them a way out.
- Reject control characters in `protocol.ValidateHello` strings, as `POST /api/v1/devices` now does.
