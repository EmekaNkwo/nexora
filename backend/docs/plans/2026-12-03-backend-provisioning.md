# Backend provisioning — implementation plan

Spec: `backend/docs/specs/2026-12-03-backend-provisioning-design.md` (binding). Branch `feat/backend-provisioning` (from `feat/go-backend`).

Tasks A, B and C touch disjoint files and run in parallel; D runs after all three.

## Task A — Backend: storage, registry, HTTP (spec §1)
Files: `backend/internal/store/migrations/00004_device_origin.sql`, `internal/store/devices.go` (+tests), `internal/device/registry.go` (+tests), `internal/httpapi/*` (new `provision.go` + tests, router, middleware CORS, devices list filter), `internal/app/app.go` if wiring changes.
Steps (TDD each): migration + `Insert`/`ErrDeviceExists` + origin in Device/List and Upsert leaving name/origin alone → `Registry.Register` + `View.Origin` + Hello keeps name → `POST /api/v1/devices` handler with validation table, 409, 415, 201 + event → `origin` list filter → CORS methods.
Verify: `go test -race ./internal/store/... ./internal/device/... ./internal/httpapi/... ./internal/app/...`, `go vet ./...`.
Commit(s): `feat: register devices through POST /api/v1/devices` (split store/registry/http commits if natural).

## Task B — Emulator: power on + restore (spec §2)
Files: `backend/internal/emulator/` (new `provisioned.go`, `runner.go`, `restore.go` + tests; `control.go` route), `backend/cmd/emulator/main.go` (flag, Runner use), `docker-compose.yml` (emulator `--backend http://nexora:8080`).
Do not import backend internal packages other than `pkg/protocol`; restore parses the REST JSON itself.
Verify: `go test -race ./internal/emulator/... ./cmd/emulator/...`.
Commit(s): `feat: power on provisioned devices in the emulator`, `feat: restore provisioned devices on emulator start`.

## Task C — Frontend (spec §3)
Files: `frontend/src/services/provisioning/backendProvisioning.ts` (+test), `frontend/src/services/provisioning/backendProvisionDriver.ts` (+test), `frontend/src/services/platform/platform.ts` (branch), `platform.backendMode.test.ts`, `frontend/src/components/devices/ProvisionDeviceDialog.tsx` (hide Group in backend mode, map registration form errors, retry skip-register).
Contract with A/B is the spec; do not wait for them (mock fetch/bus).
Verify: `npm run typecheck && npm run lint && npm test`.
Commit: `feat: provision devices through the backend in backend mode`.

## Task D — Integration, e2e, docs (spec §4, after A–C)
`backend/test/integration` provisioning case; `frontend/e2e/backend-provisioning.spec.ts`; README section; full verification (`golangci-lint run ./...`, `make cover`, `make test-integration`, frontend suite, `docker compose up --build` + e2e).
Commit: `test: cover provisioning end to end`, `docs: document device provisioning`.
